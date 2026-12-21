package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClientLogGravaNoDiagnostico(t *testing.T) {
	dir := t.TempDir()
	setupDiagLog(dir, "teste")
	req := httptest.NewRequest(http.MethodPost, "/api/client-log",
		strings.NewReader("importar-xml: arquivo escolhido: produtos.xml (11253 bytes)"))
	rec := httptest.NewRecorder()
	clientLog(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, esperado 204", rec.Code)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "diagnostico.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "MarKys PDV "+appVersion+" iniciado (teste)") {
		t.Fatalf("log sem linha de início:\n%s", raw)
	}
	if !strings.Contains(string(raw), "[tela] importar-xml: arquivo escolhido") {
		t.Fatalf("log sem passo da tela:\n%s", raw)
	}
}
