package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"example.com/markys-pdv/internal/licenca"
)

// 1) Código de suporte: uso único de verdade, mesmo tirando hífens/quebras.
func TestLote3SupportCodeReuseWithoutHyphens(t *testing.T) {
	rodada3AnchorTemp(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	original := supportCodePublicKey
	supportCodePublicKey = func() ed25519.PublicKey { return pub }
	t.Cleanup(func() { supportCodePublicKey = original })

	app := newRodada3TestApp(t)
	code, err := licenca.GerarCodigoSuporte(priv, app.machineCode(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	try := func(c string) int {
		body := fmt.Sprintf(`{"code":%q,"name":"Suporte","password":"senha-master-123"}`, c)
		return rodada3Request(t, app.authSupportMaster, http.MethodPost, "/api/auth/support-master", body, "").Code
	}
	if got := try(code); got != 200 {
		t.Fatalf("primeiro uso: esperado 200, veio %d", got)
	}
	// Mesmo código, sem hífens no corpo (prefixo MKSUP- mantido).
	parts := strings.SplitN(code, "-", 2)
	noHyphens := parts[0] + "-" + strings.ReplaceAll(parts[1], "-", "")
	if got := try(noHyphens); got != http.StatusConflict {
		t.Fatalf("reuso sem hífens: esperado 409, veio %d", got)
	}
	withBreaks := strings.ReplaceAll(code, "-", "-\n")
	if got := try(withBreaks); got != http.StatusConflict {
		t.Fatalf("reuso com quebras: esperado 409, veio %d", got)
	}
	lower := strings.ToLower(code)
	if got := try(lower); got != http.StatusConflict {
		t.Fatalf("reuso em minúsculas: esperado 409, veio %d", got)
	}
}

// 2) Mobile respeita papel: estoquista não vira caixa.
func TestLote3MobileStockkeeperDenied(t *testing.T) {
	app := newRodada3TestApp(t)
	token := mobileSession(t, app, "estoque1", "stockkeeper", true)
	if rec := mobileRequest(app, token, "GET", "/api/products/search?q=x", ""); rec.Code != 403 {
		t.Fatalf("estoquista mobile busca: esperado 403, veio %d", rec.Code)
	}
	if rec := mobileRequest(app, token, "POST", "/api/sales", `{"items":[],"payments":[]}`); rec.Code != 403 {
		t.Fatalf("estoquista mobile venda: esperado 403, veio %d", rec.Code)
	}
	if rec := mobileRequest(app, token, "GET", "/api/cash", ""); rec.Code != 403 {
		t.Fatalf("estoquista mobile caixa: esperado 403, veio %d", rec.Code)
	}
	// Operador de caixa continua operando o mobile.
	cashier := mobileSession(t, app, "caixa1", "cashier", true)
	if rec := mobileRequest(app, cashier, "GET", "/api/products/search?q=x", ""); rec.Code != 200 {
		t.Fatalf("operador mobile busca: esperado 200, veio %d %s", rec.Code, rec.Body.String())
	}
}

// 3) Ativação revalidada: editar o banco não ativa.
func TestLote3EditedDatabaseDoesNotActivate(t *testing.T) {
	db := openLicenseTestDB(t)
	start := time.Now().AddDate(0, 0, -30)
	if _, err := ensureLicenseState(db, start); err != nil {
		t.Fatal(err)
	}
	app := &App{db: db, masterDB: db}
	if !app.licenseBlocked() {
		t.Fatal("teste vencido deveria bloquear")
	}
	// Chave inventada gravada direto no banco.
	if _, err := db.Exec(`UPDATE license_state SET activated_key='MKPDV-XXXX-XXXX', customer_name='Pirata' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if !app.licenseBlocked() {
		t.Fatal("chave inventada no banco não pode ativar")
	}
	// legacy=1 editado depois do teste começar (âncora já existe sem ativação).
	if _, err := db.Exec(`UPDATE license_state SET activated_key='', legacy=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if !app.licenseBlocked() {
		t.Fatal("legacy=1 editado não pode ativar")
	}
	st, err := ensureLicenseState(db, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := st.statusAt(time.Now()); status == "ativada" {
		t.Fatal("estado editado não pode constar ativada")
	}
}

// 4) Login e manager-verify com limite de tentativas.
func TestLote3LoginRateLimit(t *testing.T) {
	app := newRodada3TestApp(t)
	hash, err := passwordHash("senha-certa-123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.db.Exec("INSERT INTO users(username,password_hash,display_name,role,active) VALUES('gerente-limite',?,'Gerente','manager',1)", hash); err != nil {
		t.Fatal(err)
	}
	login := func(password string) int {
		body := fmt.Sprintf(`{"company_id":0,"username":"gerente-limite","password":%q}`, password)
		return rodada3Request(t, app.authLogin, http.MethodPost, "/api/auth/login", body, "").Code
	}
	blocked := false
	for i := 0; i < 15; i++ {
		if login("errada") == http.StatusTooManyRequests {
			blocked = true
			break
		}
	}
	if !blocked {
		t.Fatal("login deveria bloquear após tentativas repetidas")
	}
	if got := login("senha-certa-123"); got != http.StatusTooManyRequests {
		t.Fatalf("durante bloqueio nem a senha certa entra: esperado 429, veio %d", got)
	}
}

func TestLote3ManagerVerifyRateLimit(t *testing.T) {
	app := newRodada3TestApp(t)
	hash, err := passwordHash("senha-gerente-123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.db.Exec("INSERT INTO users(username,password_hash,display_name,role,active) VALUES('gerente-verify',?,'Gerente','manager',1)", hash); err != nil {
		t.Fatal(err)
	}
	blocked := false
	for i := 0; i < 15; i++ {
		rec := rodada3Request(t, app.authManagerVerify, http.MethodPost, "/api/auth/manager-verify",
			`{"username":"gerente-verify","password":"errada"}`, "")
		if rec.Code == http.StatusTooManyRequests {
			blocked = true
			break
		}
	}
	if !blocked {
		t.Fatal("manager-verify deveria bloquear após tentativas repetidas")
	}
}

// 5) XSS: nome do operador escapado no cabeçalho do caixa.
func TestLote3OperatorNameEscaped(t *testing.T) {
	raw, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	idx := strings.Index(html, "refreshPosHeader")
	if idx < 0 {
		t.Fatal("refreshPosHeader não encontrado")
	}
	window := html[idx:]
	if end := strings.Index(window, "MutationObserver"); end > 0 {
		window = window[:end]
	}
	if strings.Contains(window, "'+operator+'") || strings.Contains(window, "'+terminal+'") {
		t.Fatal("cabeçalho do caixa injeta operador/terminal sem escapar (XSS)")
	}
}

// 6) client-log sem login não enche disco: limite por origem.
func TestLote3ClientLogRateLimit(t *testing.T) {
	limited := false
	for i := 0; i < 200; i++ {
		rec := rodada3Request(t, clientLog, http.MethodPost, "/api/client-log", "erro qualquer", "")
		if rec.Code == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("client-log deveria limitar requisições repetidas sem login")
	}
}
