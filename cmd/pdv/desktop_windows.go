//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type desktopConfig struct {
	Mode   string `json:"mode"`
	Server string `json:"server,omitempty"`
}

type desktopHandler struct {
	configPath string
	config     desktopConfig
	configured bool
	target     *url.URL
	proxy      *httputil.ReverseProxy
	assets     http.Handler
	serverCmd  *exec.Cmd
	// serverDone fecha quando o processo servidor termina (Wait na
	// goroutine de startLocalServer). Sem isso, filho morto não era
	// detectado e a janela esperava o tempo esgotar para sumir.
	serverDone    chan struct{}
	serverWaitErr error
	// startupErr: falha ao abrir (banco corrompido, porta ocupada etc.).
	// A janela ABRE mostrando a tela de recuperação em vez de nem aparecer.
	startupErr string
	dataDir    string
	// recoverNext: usuário clicou em restaurar backup; a próxima subida
	// do servidor leva PDV_RECUPERAR_BACKUP=1.
	recoverNext bool
}

func runDesktop() error {
	if dir, err := os.UserConfigDir(); err == nil {
		setupDiagLog(filepath.Join(dir, "MARKYS"), "janela")
	}
	handler, err := newDesktopHandler()
	if err != nil {
		return err
	}
	bridge := &DesktopBridge{}
	err = wails.Run(&options.App{
		Bind: []interface{}{bridge},
		OnStartup: func(ctx context.Context) {
			bridge.ctx = ctx
			log.Printf("janela: OnStartup")
		},
		OnDomReady: func(context.Context) { log.Printf("janela: OnDomReady") },
		OnBeforeClose: func(context.Context) bool {
			log.Printf("janela: OnBeforeClose (fechamento solicitado)")
			return false
		},
		Title:            "MARKYS PDV",
		Width:            1440,
		Height:           920,
		MinWidth:         1050,
		MinHeight:        700,
		WindowStartState: options.Maximised,
		BackgroundColour: &options.RGBA{R: 12, G: 20, B: 36, A: 255},
		AssetServer:      &assetserver.Options{Handler: handler},
		OnShutdown:       func(context.Context) { log.Printf("janela encerrada normalmente"); handler.close() },
	})
	if err != nil {
		handler.close()
	}
	return err
}

// DesktopBridge expõe à tela o diálogo de arquivo NATIVO do Windows.
// Relato do dan: ao escolher o XML pelo <input type=file> do WebView2, a
// janela sumia (processo continuava vivo no Gerenciador de Tarefas) —
// renderer/diálogo do WebView2 morrendo. Com o diálogo nativo do Wails,
// quem lê o arquivo é o Go e a janela não depende do input HTML.
type DesktopBridge struct{ ctx context.Context }

type xmlFileResult struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// OpenXMLFile abre o seletor nativo e devolve nome+conteúdo do XML.
// Cancelar devolve Name vazio, sem erro.
func (b *DesktopBridge) OpenXMLFile() (xmlFileResult, error) {
	log.Printf("janela: abrindo diálogo nativo de arquivo (XML)")
	path, err := wailsruntime.OpenFileDialog(b.ctx, wailsruntime.OpenDialogOptions{
		Title: "Escolher arquivo XML de produtos",
		Filters: []wailsruntime.FileFilter{
			{DisplayName: "Arquivo XML (*.xml)", Pattern: "*.xml"},
		},
	})
	if err != nil {
		log.Printf("janela: diálogo de arquivo falhou: %v", err)
		return xmlFileResult{}, err
	}
	if path == "" {
		log.Printf("janela: diálogo de arquivo cancelado")
		return xmlFileResult{}, nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return xmlFileResult{}, err
	}
	if st.Size() > 20<<20 {
		return xmlFileResult{}, fmt.Errorf("arquivo muito grande (%d MB); o limite é 20 MB", st.Size()>>20)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		log.Printf("janela: leitura do XML falhou: %v", err)
		return xmlFileResult{}, err
	}
	log.Printf("janela: XML escolhido e lido: %s (%d bytes)", filepath.Base(path), len(raw))
	return xmlFileResult{Name: filepath.Base(path), Content: string(raw)}, nil
}

func newDesktopHandler() (*desktopHandler, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("não foi possível localizar a pasta de configuração do Windows: %w", err)
	}
	base := filepath.Join(dir, "MARKYS")
	if err := os.MkdirAll(base, 0700); err != nil {
		return nil, err
	}
	root, err := fs.Sub(assets, "web")
	if err != nil {
		return nil, err
	}
	h := &desktopHandler{configPath: filepath.Join(base, "desktop.json"), assets: http.FileServer(http.FS(root))}
	if exe, err := os.Executable(); err == nil {
		h.dataDir = filepath.Join(filepath.Dir(exe), "data")
	}
	raw, err := os.ReadFile(h.configPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		// Janela abre com a tela de recuperação; erro invisível era o
		// defeito do item 14 da auditoria.
		h.startupErr = fmt.Sprintf("Não foi possível ler a configuração do MARKYS PDV (%v). Tente de novo ou volte à configuração inicial.", err)
		log.Printf("janela: %s", h.startupErr)
		return h, nil
	}
	if err == nil {
		if err := json.Unmarshal(raw, &h.config); err != nil {
			h.startupErr = "A configuração do MARKYS PDV está inválida. Volte à configuração inicial para escolher servidor ou cliente de novo; seus dados de venda não são apagados."
			log.Printf("janela: configuração inválida: %v", err)
			return h, nil
		}
		if err := h.activate(h.config); err != nil {
			h.startupErr = err.Error()
			log.Printf("janela: servidor não abriu, mostrando tela de recuperação: %s", h.startupErr)
		}
	}
	return h, nil
}

func (h *desktopHandler) activate(cfg desktopConfig) error {
	var backend string
	switch cfg.Mode {
	case "server":
		if err := h.startLocalServer(); err != nil {
			return err
		}
		backend = "http://127.0.0.1:2222"
	case "client":
		backend = strings.TrimRight(cfg.Server, "/")
		if backend == "" {
			return errors.New("informe o endereço do computador servidor")
		}
		if err := checkBackend(backend); err != nil {
			return fmt.Errorf("não foi possível conectar ao servidor MARKYS: %w", err)
		}
	default:
		return errors.New("selecione se este computador será servidor ou cliente")
	}
	target, err := url.Parse(backend)
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
		return errors.New("endereço do servidor inválido")
	}
	h.target = target
	h.proxy = httputil.NewSingleHostReverseProxy(target)
	h.proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("proxy: servidor indisponível em %s %s: %v", r.Method, r.URL.Path, err)
		http.Error(w, "Servidor MARKYS indisponível. Confira a conexão com a rede local.", http.StatusBadGateway)
	}
	h.config = cfg
	h.configured = true
	return nil
}

// tailBuffer guarda só o fim da saída do servidor filho (a mensagem fatal
// fica no fim). Antes a saída era descartada e o cliente não via nada.
type tailBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, err := b.buf.Write(p)
	if b.buf.Len() > 64<<10 {
		b.buf.Next(b.buf.Len() - (64 << 10))
	}
	return n, err
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (h *desktopHandler) startLocalServer() error {
	if err := checkBackend("http://127.0.0.1:2222"); err == nil {
		// Reuse a compatible local server left running after an unexpected desktop exit.
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	appDir := filepath.Dir(exe)
	dataDir := filepath.Join(appDir, "data")
	h.dataDir = dataDir
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return fmt.Errorf("Não foi possível acessar a pasta de dados (%s): %w", dataDir, err)
	}
	env := map[string]string{
		"PDV_INTERNAL_SERVER": "1",
		"PDV_ADDR":            "0.0.0.0:2222",
		"PDV_DB":              filepath.Join(dataDir, "markys-pdv.db"),
	}
	if h.recoverNext {
		// Só chega aqui pelo botão "Restaurar backup" da tela de
		// recuperação: pedido explícito do usuário.
		env["PDV_RECUPERAR_BACKUP"] = "1"
		h.recoverNext = false
		log.Printf("janela: restauração de backup pedida pelo usuário")
	}
	cmd := exec.Command(exe)
	cmd.Env = replaceEnv(os.Environ(), env)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	output := &tailBuffer{}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("Não foi possível iniciar o serviço local do MARKYS PDV: %w", err)
	}
	h.serverCmd = cmd
	done := make(chan struct{})
	h.serverDone = done
	go func() {
		h.serverWaitErr = cmd.Wait()
		close(done)
	}()
	// 45s: a conferência de integridade de um banco grande leva segundos;
	// filho que morre (corrupção, porta ocupada) é detectado na hora pelo
	// canal done, sem esperar o prazo.
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if err := checkBackend("http://127.0.0.1:2222"); err == nil {
			return nil
		}
		select {
		case <-done:
			if message := extractFatalMessage(output.String()); message != "" {
				log.Printf("janela: servidor encerrou na abertura: %s", message)
				return errors.New(message)
			}
			log.Printf("janela: servidor encerrou na abertura (%v); saída: %s", h.serverWaitErr, tailLines(output.String(), 5))
			return fmt.Errorf("O serviço local do MARKYS PDV encerrou antes de ficar pronto. Fale com o suporte no WhatsApp %s e, se pedirem, envie o arquivo diagnostico.log da pasta de dados.", supportWhatsApp)
		case <-time.After(250 * time.Millisecond):
		}
	}
	_ = cmd.Process.Kill()
	<-done
	log.Printf("janela: servidor não respondeu em 45s; saída: %s", tailLines(output.String(), 5))
	return fmt.Errorf("O servidor local do MARKYS PDV demorou demais para abrir. Feche o programa, abra de novo e, se repetir, fale com o suporte no WhatsApp %s.", supportWhatsApp)
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

func replaceEnv(current []string, values map[string]string) []string {
	out := make([]string, 0, len(current)+len(values))
	for _, entry := range current {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := values[strings.ToUpper(key)]; !replaced {
			out = append(out, entry)
		}
	}
	for key, value := range values {
		out = append(out, key+"="+value)
	}
	return out
}

func checkBackend(base string) error {
	client := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := client.Get(strings.TrimRight(base, "/") + "/api/health")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("o servidor respondeu com status %d", resp.StatusCode)
	}
	var health struct {
		Status  string `json:"status"`
		Product string `json:"product"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&health); err != nil {
		return fmt.Errorf("resposta de saúde inválida: %w", err)
	}
	if health.Status != "ok" || health.Product != "MARKYS PDV" {
		return errors.New("o endereço não respondeu como um servidor MARKYS PDV")
	}
	return nil
}

func (h *desktopHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/__desktop/config" && r.Method == http.MethodPost {
		h.saveConfig(w, r)
		return
	}
	if r.Method == http.MethodPost {
		switch r.URL.Path {
		case "/__desktop/retry":
			h.retryStartup(w, false)
			return
		case "/__desktop/recover":
			h.retryStartup(w, true)
			return
		case "/__desktop/reset-config":
			h.resetConfig(w)
			return
		}
	}
	if r.URL.Path == "/__desktop/status" {
		if h.configured {
			_ = json.NewEncoder(w).Encode(map[string]any{"configured": true, "mode": h.config.Mode})
		} else {
			_ = json.NewEncoder(w).Encode(map[string]any{"configured": false, "error": h.startupErr})
		}
		return
	}
	if h.startupErr != "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, h.startupErrorHTML())
		return
	}
	if !h.configured {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, desktopSetupHTML)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" {
		h.proxy.ServeHTTP(w, r)
		return
	}
	h.assets.ServeHTTP(w, r)
}

func (h *desktopHandler) saveConfig(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var cfg desktopConfig
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		http.Error(w, "Dados de configuração inválidos.", http.StatusBadRequest)
		return
	}
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	cfg.Server = strings.TrimSpace(cfg.Server)
	if cfg.Mode == "client" {
		if !strings.Contains(cfg.Server, "://") {
			cfg.Server = "http://" + cfg.Server
		}
		u, err := url.Parse(cfg.Server)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			http.Error(w, "Informe um endereço válido, por exemplo http://192.168.0.10:2222.", http.StatusBadRequest)
			return
		}
		if _, _, err := net.SplitHostPort(u.Host); err != nil && !strings.Contains(u.Host, ":") {
			u.Host = net.JoinHostPort(u.Host, "2222")
		}
		cfg.Server = strings.TrimRight(u.String(), "/")
		if err := checkBackend(cfg.Server); err != nil {
			http.Error(w, "Não foi possível acessar o servidor. Confira o endereço e se os dois computadores estão na mesma rede.", http.StatusBadGateway)
			return
		}
	} else if cfg.Mode != "server" {
		http.Error(w, "Selecione servidor ou cliente.", http.StatusBadRequest)
		return
	}
	if cfg.Mode == "server" {
		if err := h.startLocalServer(); err != nil {
			if strings.HasPrefix(err.Error(), corruptMessagePrefix) {
				// Banco corrompido já na primeira configuração (ex.:
				// reinstalação sobre a pasta de dados): cai na tela de
				// recuperação com o botão de restaurar, sem beco. A
				// configuração só é salva quando o servidor abrir; na
				// próxima abertura o usuário escolhe "servidor" de novo.
				h.config = cfg
				h.startupErr = err.Error()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true}`))
				return
			}
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		http.Error(w, "Não foi possível salvar a configuração.", http.StatusInternalServerError)
		return
	}
	if err := os.WriteFile(h.configPath+".tmp", data, 0600); err != nil {
		http.Error(w, "Não foi possível salvar a configuração.", http.StatusInternalServerError)
		return
	}
	if err := os.Rename(h.configPath+".tmp", h.configPath); err != nil {
		http.Error(w, "Não foi possível concluir a configuração.", http.StatusInternalServerError)
		return
	}
	target := "http://127.0.0.1:2222"
	if cfg.Mode == "client" {
		target = cfg.Server
	}
	u, _ := url.Parse(target)
	h.target = u
	h.proxy = httputil.NewSingleHostReverseProxy(u)
	h.proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("proxy: servidor indisponível em %s %s: %v", r.Method, r.URL.Path, err)
		http.Error(w, "Servidor MARKYS indisponível. Confira a conexão com a rede local.", http.StatusBadGateway)
	}
	h.config, h.configured = cfg, true
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// retryStartup tenta abrir de novo a partir da tela de recuperação.
// recover=true só pelo botão de restaurar backup (confirmação na tela).
func (h *desktopHandler) retryStartup(w http.ResponseWriter, recover bool) {
	if recover {
		if !strings.HasPrefix(h.startupErr, corruptMessagePrefix) {
			http.Error(w, "A restauração de backup só está disponível quando o banco está corrompido.", http.StatusConflict)
			return
		}
		h.recoverNext = true
	}
	if err := h.activate(h.config); err != nil {
		h.recoverNext = false
		h.startupErr = err.Error()
		log.Printf("janela: nova tentativa falhou: %s", h.startupErr)
		http.Error(w, h.startupErr, http.StatusConflict)
		return
	}
	h.startupErr = ""
	// Recuperação vinda da primeira configuração: agora que abriu, salva a
	// escolha para a próxima abertura ir direto ao sistema.
	if _, err := os.Stat(h.configPath); errors.Is(err, os.ErrNotExist) && h.config.Mode != "" {
		if data, err := json.MarshalIndent(h.config, "", "  "); err == nil {
			if err := os.WriteFile(h.configPath+".tmp", data, 0600); err == nil {
				_ = os.Rename(h.configPath+".tmp", h.configPath)
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// resetConfig apaga só o desktop.json (servidor/cliente) e volta à tela de
// configuração inicial. Dados de venda não são tocados.
func (h *desktopHandler) resetConfig(w http.ResponseWriter) {
	if err := os.Remove(h.configPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		http.Error(w, "Não foi possível voltar à configuração inicial.", http.StatusInternalServerError)
		return
	}
	h.config = desktopConfig{}
	h.configured = false
	h.startupErr = ""
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// startupErrorHTML é a tela que aparece quando o servidor não abre: o
// cliente vê o motivo, o caminho de recuperação e o WhatsApp do suporte,
// em vez de a janela simplesmente não abrir.
func (h *desktopHandler) startupErrorHTML() string {
	recoverButton := ""
	if strings.HasPrefix(h.startupErr, corruptMessagePrefix) && h.config.Mode == "server" && h.dataDir != "" {
		if backupPath, backupMod, ok := findLatestValidBackup(h.dataDir); ok {
			recoverButton = fmt.Sprintf(`<button id="recover">Restaurar backup de %s e abrir</button>
<p class="warn">Atenção: o sistema volta ao estado do backup (%s). Vendas feitas depois dessa data não estarão nele. O banco atual corrompido fica preservado em cópia datada, sem apagar nada.</p>`,
				backupMod.Format("02/01/2006 às 15:04"), html.EscapeString(filepath.Base(backupPath)))
		}
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="pt-BR"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Recuperação | MARKYS PDV</title><style>
*{box-sizing:border-box}body{margin:0;min-height:100vh;display:grid;place-items:center;background:radial-gradient(circle at 20%% 10%%,#263754,#0c1424 55%%);font:15px Segoe UI,Arial;color:#f7f4ed}
.panel{width:min(680px,92vw);padding:42px;border:1px solid #b89b623d;border-radius:24px;background:#111d30ed;box-shadow:0 28px 90px #0008}
.brand{color:#d8bd82;letter-spacing:.28em;font-size:12px;font-weight:700}.eyebrow{color:#e8c98b;text-transform:uppercase;letter-spacing:.16em;font-size:11px;margin-top:36px}
h1{font-size:30px;font-weight:600;margin:10px 0}p{color:#c3cbd7;line-height:1.65}.warn{color:#e8c98b;font-size:13px}
button{margin-top:16px;width:100%%;padding:16px;border:0;border-radius:11px;background:linear-gradient(110deg,#d9c18b,#a8874d);color:#172033;font-weight:700;font-size:15px;cursor:pointer}
button.secondary{background:transparent;border:1px solid #ffffff30;color:#f7f4ed}
#message{min-height:24px;color:#e8c98b;font-size:13px;margin-top:14px;line-height:1.5}
</style></head><body><main class="panel"><div class="brand">MARKYS <span style="color:#fff">PDV</span></div>
<div class="eyebrow">O sistema não abriu</div><h1>Precisamos resolver isto antes de vender</h1>
<p>%s</p>
%s
<button id="retry" class="secondary">Tentar abrir de novo</button>
<button id="reset" class="secondary">Voltar à configuração inicial (servidor/cliente)</button>
<div id="message" role="status"></div>
</main><script>
async function post(path,confirmText){const msg=document.getElementById("message");
if(confirmText&&!confirm(confirmText))return;
msg.textContent="Aguarde...";
try{const r=await fetch(path,{method:"POST"});const body=await r.text();
if(!r.ok)throw new Error(body);location.reload()}catch(e){msg.textContent=e.message}}
document.getElementById("retry").addEventListener("click",()=>post("/__desktop/retry"));
document.getElementById("reset").addEventListener("click",()=>post("/__desktop/reset-config","Voltar à configuração inicial? Os dados de venda não são apagados."));
const recover=document.getElementById("recover");
if(recover)recover.addEventListener("click",()=>post("/__desktop/recover","Restaurar o backup e abrir o sistema? Vendas depois da data do backup não estarão nele. O banco atual fica preservado em cópia."));
</script></body></html>`, html.EscapeString(h.startupErr), recoverButton)
}

func (h *desktopHandler) close() {
	if h.serverCmd != nil && h.serverCmd.Process != nil {
		_ = h.serverCmd.Process.Kill()
		if h.serverDone != nil {
			<-h.serverDone
		} else {
			_, _ = h.serverCmd.Process.Wait()
		}
	}
}

// showFatalMessageBox mostra o erro numa caixa do Windows quando nem a
// janela conseguiu abrir (sem console, o log sozinho seria invisível).
func showFatalMessageBox(title, message string) {
	user32 := syscall.NewLazyDLL("user32.dll")
	messageBox := user32.NewProc("MessageBoxW")
	titlePtr, err1 := syscall.UTF16PtrFromString(title)
	messagePtr, err2 := syscall.UTF16PtrFromString(message)
	if err1 != nil || err2 != nil {
		return
	}
	const mbOK = 0x00000000
	const mbIconError = 0x00000010
	_, _, _ = messageBox.Call(0, uintptr(unsafe.Pointer(messagePtr)), uintptr(unsafe.Pointer(titlePtr)), mbOK|mbIconError)
}

const desktopSetupHTML = `<!doctype html>
<html lang="pt-BR"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Configuração | MARKYS PDV</title><style>
*{box-sizing:border-box}body{margin:0;min-height:100vh;display:grid;place-items:center;background:radial-gradient(circle at 20% 10%,#263754,#0c1424 55%);font:15px Segoe UI,Arial;color:#f7f4ed}
.panel{width:min(680px,92vw);padding:42px;border:1px solid #b89b623d;border-radius:24px;background:#111d30ed;box-shadow:0 28px 90px #0008}
.brand{color:#d8bd82;letter-spacing:.28em;font-size:12px;font-weight:700}.eyebrow{color:#c6aa70;text-transform:uppercase;letter-spacing:.16em;font-size:11px;margin-top:36px}
h1{font-size:32px;font-weight:600;margin:10px 0}p{color:#c3cbd7;line-height:1.65}.choices{display:grid;grid-template-columns:1fr 1fr;gap:14px;margin:28px 0}
.choice{padding:20px;border:1px solid #ffffff24;border-radius:16px;background:#ffffff08;cursor:pointer}.choice.active{border-color:#d5b875;background:#d5b87514}.choice strong{display:block;margin-bottom:8px}.choice span{font-size:13px;color:#b9c2cf;line-height:1.5}
label{display:block;color:#d8bd82;font-size:13px;margin:18px 0 8px}input{width:100%;padding:15px;border-radius:11px;border:1px solid #ffffff30;background:#0b1423;color:white;font-size:15px}
button{margin-top:24px;width:100%;padding:16px;border:0;border-radius:11px;background:linear-gradient(110deg,#d9c18b,#a8874d);color:#172033;font-weight:700;font-size:15px;cursor:pointer}
#serverField{display:none}#message{min-height:24px;color:#e8c98b;font-size:13px;margin-top:14px}
@media(max-width:560px){.panel{padding:26px}.choices{grid-template-columns:1fr}h1{font-size:26px}}
</style></head><body><main class="panel"><div class="brand">MARKYS <span style="color:#fff">PDV</span></div>
<div class="eyebrow">Configuração inicial</div><h1>Como este computador vai operar?</h1>
<p>Escolha como o MARKYS PDV participará da rede da sua loja. Todos os computadores clientes compartilharão os mesmos dados do servidor.</p>
<div class="choices"><div class="choice active" data-mode="server"><strong>Computador principal</strong><span>Hospeda o banco de dados e compartilha o PDV com os demais computadores.</span></div>
<div class="choice" data-mode="client"><strong>Conectar a um servidor</strong><span>Usa os dados do computador principal. Não cria um banco separado.</span></div></div>
<div id="serverField"><label for="server">Endereço do computador principal</label><input id="server" placeholder="http://192.168.0.10:2222" autocomplete="url"></div>
<button id="continue">Continuar</button><div id="message" role="status"></div>
</main><script>
let mode="server";document.querySelectorAll(".choice").forEach(el=>el.addEventListener("click",()=>{mode=el.dataset.mode;document.querySelectorAll(".choice").forEach(x=>x.classList.toggle("active",x===el));document.getElementById("serverField").style.display=mode==="client"?"block":"none"}));
document.getElementById("continue").addEventListener("click",async()=>{const btn=document.getElementById("continue"),msg=document.getElementById("message");btn.disabled=true;msg.textContent="Verificando e preparando a conexão...";try{const response=await fetch("/__desktop/config",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({mode,server:document.getElementById("server").value})});const body=await response.text();if(!response.ok)throw new Error(body);location.reload()}catch(e){msg.textContent=e.message;btn.disabled=false}});
</script></body></html>`
