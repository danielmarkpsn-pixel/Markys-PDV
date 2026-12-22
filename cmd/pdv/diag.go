package main

import (
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Log de diagnóstico em arquivo: se o sistema fechar sozinho no PC do
// cliente, o dan pode pedir esse arquivo e ver onde parou.
// Servidor: diagnostico.log na pasta de dados (ao lado do banco).
// Janela (Windows): %AppData%\MARKYS\diagnostico.log.
const appVersion = "1.0.1"

var diagOnce sync.Once

func setupDiagLog(dir, modo string) {
	diagOnce.Do(func() {
		if dir == "" {
			return
		}
		_ = os.MkdirAll(dir, 0750)
		path := filepath.Join(dir, "diagnostico.log")
		// Não deixa o log crescer sem limite: acima de 2 MB, recomeça.
		if st, err := os.Stat(path); err == nil && st.Size() > 2<<20 {
			_ = os.Rename(path, path+".anterior")
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0640)
		if err != nil {
			return
		}
		log.SetOutput(io.MultiWriter(os.Stderr, f))
		log.SetFlags(log.LstdFlags | log.Lmicroseconds)
		log.Printf("=== MarKys PDV %s iniciado (%s) | %s/%s | pid %d | log em %s",
			appVersion, modo, runtime.GOOS, runtime.GOARCH, os.Getpid(), path)
	})
}

// clientLog recebe erros e passos da tela (JS) e grava no diagnóstico.
// Assim, se a janela fechar ao escolher um arquivo, o log mostra o
// último passo que a tela conseguiu registrar.
// clientLog é aceito sem login (registra o último passo da tela mesmo com
// teste vencido), então tem teto por origem: sem limite, qualquer aparelho
// da rede enchia o disco e forjava linhas do diagnóstico.
var clientLogHits = struct {
	sync.Mutex
	items map[string][]time.Time
}{items: map[string][]time.Time{}}

const clientLogMaxPerMinute = 60

func clientLogAllowed(r *http.Request) bool {
	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(ip); err == nil {
		ip = host
	}
	now := time.Now()
	clientLogHits.Lock()
	defer clientLogHits.Unlock()
	hits := clientLogHits.items[ip][:0]
	for _, at := range clientLogHits.items[ip] {
		if now.Sub(at) < time.Minute {
			hits = append(hits, at)
		}
	}
	if len(hits) >= clientLogMaxPerMinute {
		clientLogHits.items[ip] = hits
		return false
	}
	clientLogHits.items[ip] = append(hits, now)
	if len(clientLogHits.items) > 4096 {
		for k, v := range clientLogHits.items {
			if len(v) == 0 || now.Sub(v[len(v)-1]) >= time.Minute {
				delete(clientLogHits.items, k)
			}
		}
	}
	return true
}

func clientLog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Método não permitido.", http.StatusMethodNotAllowed)
		return
	}
	if !clientLogAllowed(r) {
		http.Error(w, "Muitos registros de diagnóstico. Aguarde um minuto.", http.StatusTooManyRequests)
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	// Uma linha só, curta: sem forjar entradas do log com quebras.
	msg := strings.Join(strings.Fields(string(raw)), " ")
	if len(msg) > 500 {
		msg = msg[:500]
	}
	if msg != "" {
		log.Printf("[tela] %s", msg)
	}
	w.WriteHeader(http.StatusNoContent)
}
