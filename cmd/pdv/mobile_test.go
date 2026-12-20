package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func mobileSession(t *testing.T, app *App, username, role string, mobile bool) string {
	t.Helper()
	res, err := app.db.Exec("INSERT INTO users(username,password_hash,display_name,role,active) VALUES(?,'unused',?,?,1)", username, username, role)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	token := "mobile-test-" + username
	sessionStore.Lock()
	sessionStore.items[token] = sessionInfo{userID: id, companyID: 0, expires: time.Now().Add(time.Hour), mobile: mobile}
	sessionStore.Unlock()
	t.Cleanup(func() {
		sessionStore.Lock()
		delete(sessionStore.items, token)
		sessionStore.Unlock()
	})
	return token
}

func mobileRequest(app *App, token, method, path, body string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/products/search", app.productSearch)
	mux.HandleFunc("/api/sales", app.sales)
	mux.HandleFunc("/api/cash", app.cash)
	mux.HandleFunc("/api/users", app.users)
	mux.HandleFunc("/api/reports/day", app.reportDay)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "markys_session", Value: token})
	rec := httptest.NewRecorder()
	app.authMiddleware(mux).ServeHTTP(rec, req)
	return rec
}

// Sessão mobile (mesmo de gerente) só opera o caixa; venda cai no caixa
// aberto no PC e baixa estoque.
func TestMobileSessionOnlyCashRegister(t *testing.T) {
	app := newRodada3TestApp(t)
	if _, err := app.db.Exec("INSERT INTO products(code,name,unit,price_cents,stock,active) VALUES('1','Coca 2L','UN',1099,10,1)"); err != nil {
		t.Fatal(err)
	}
	// Caixa aberto no PC (terminal próprio do navegador do PC).
	pcKey := "pc-browser-terminal-key-123456"
	if _, _, err := resolveCashTerminal(app.db, pcKey); err != nil {
		t.Fatal(err)
	}
	var terminalID int64
	if err := app.db.QueryRow("SELECT id FROM cash_terminals WHERE device_key=?", pcKey).Scan(&terminalID); err != nil {
		t.Fatal(err)
	}
	if _, err := app.db.Exec("INSERT INTO cash_sessions(terminal_id,terminal_code,opening_amount_cents,status) VALUES(?,'Caixa 01',0,'open')", terminalID); err != nil {
		t.Fatal(err)
	}

	token := mobileSession(t, app, "gerente-celular", "manager", true)

	if rec := mobileRequest(app, token, "GET", "/api/users", ""); rec.Code != 403 {
		t.Fatalf("mobile em /api/users: esperado 403, veio %d", rec.Code)
	}
	if rec := mobileRequest(app, token, "GET", "/api/reports/day", ""); rec.Code != 403 {
		t.Fatalf("mobile em relatório: esperado 403, veio %d", rec.Code)
	}
	if rec := mobileRequest(app, token, "GET", "/api/products/search?q=coca", ""); rec.Code != 200 {
		t.Fatalf("busca mobile: %d %s", rec.Code, rec.Body.String())
	}
	rec := mobileRequest(app, token, "POST", "/api/sales", `{"items":[{"code":"1","quantity":2}],"customer_id":0,"payments":[{"method":"pix","amount_cents":2198}],"discount_cents":0}`)
	if rec.Code != 201 {
		t.Fatalf("venda mobile: %d %s", rec.Code, rec.Body.String())
	}
	var saleTerminal int64
	var stock float64
	if err := app.db.QueryRow("SELECT cs.terminal_id FROM sales s JOIN cash_sessions cs ON cs.id=s.cash_session_id ORDER BY s.id DESC LIMIT 1").Scan(&saleTerminal); err != nil {
		t.Fatal(err)
	}
	if saleTerminal != terminalID {
		t.Fatalf("venda mobile caiu no terminal %d, esperado o do PC %d", saleTerminal, terminalID)
	}
	if err := app.db.QueryRow("SELECT stock FROM products WHERE code='1'").Scan(&stock); err != nil {
		t.Fatal(err)
	}
	if stock != 8 {
		t.Fatalf("estoque após venda mobile: %v, esperado 8", stock)
	}
	// Sessão normal de gerente continua acessando o resto.
	desktop := mobileSession(t, app, "gerente-pc", "manager", false)
	if rec := mobileRequest(app, desktop, "GET", "/api/users", ""); rec.Code != 200 {
		t.Fatalf("gerente no PC em /api/users: %d", rec.Code)
	}
}
