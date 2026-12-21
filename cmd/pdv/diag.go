package main

import (
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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
func clientLog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Método não permitido.", http.StatusMethodNotAllowed)
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	msg := strings.TrimSpace(string(raw))
	if msg != "" {
		log.Printf("[tela] %s", msg)
	}
	w.WriteHeader(http.StatusNoContent)
}
