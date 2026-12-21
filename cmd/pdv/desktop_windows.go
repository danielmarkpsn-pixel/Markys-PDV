//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"syscall"
	"time"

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
	raw, err := os.ReadFile(h.configPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if err := json.Unmarshal(raw, &h.config); err != nil {
			return nil, fmt.Errorf("configuração do MARKYS inválida: %w", err)
		}
		if err := h.activate(h.config); err != nil {
			return nil, err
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
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return err
	}
	cmd := exec.Command(exe)
	cmd.Env = replaceEnv(os.Environ(), map[string]string{
		"PDV_INTERNAL_SERVER": "1",
		"PDV_ADDR":            "0.0.0.0:2222",
		"PDV_DB":              filepath.Join(dataDir, "markys-pdv.db"),
	})
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("não foi possível iniciar o serviço local: %w", err)
	}
	h.serverCmd = cmd
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if err := checkBackend("http://127.0.0.1:2222"); err == nil {
			return nil
		}
		if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
			return errors.New("o serviço local do MARKYS encerrou antes de ficar pronto")
		}
		time.Sleep(250 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	return errors.New("tempo esgotado ao iniciar o servidor local do MARKYS")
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
	if r.URL.Path == "/__desktop/status" {
		if h.configured {
			_ = json.NewEncoder(w).Encode(map[string]any{"configured": true, "mode": h.config.Mode})
		} else {
			_ = json.NewEncoder(w).Encode(map[string]any{"configured": false})
		}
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

func (h *desktopHandler) close() {
	if h.serverCmd != nil && h.serverCmd.Process != nil {
		_ = h.serverCmd.Process.Kill()
		_, _ = h.serverCmd.Process.Wait()
	}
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
