package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Lote 2 da auditoria 2026-12-22: fiado, relatórios e caixa.

func lote2Manager(t *testing.T, app *App) string {
	t.Helper()
	hash, err := passwordHash("gerente123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.db.Exec("INSERT INTO users(username,password_hash,display_name,role,active) VALUES('gerente',?,'Gerente','manager',1)", hash); err != nil {
		t.Fatal(err)
	}
	// sessão do gerente
	var id int64
	if err := app.db.QueryRow("SELECT id FROM users WHERE username='gerente'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	rodada3TokenSeq++
	token := fmt.Sprintf("lote2-manager-%d", rodada3TokenSeq)
	sessionStore.Lock()
	sessionStore.items[token] = sessionInfo{userID: id, companyID: app.companyID, expires: time.Now().Add(time.Hour)}
	sessionStore.Unlock()
	t.Cleanup(func() {
		sessionStore.Lock()
		delete(sessionStore.items, token)
		sessionStore.Unlock()
	})
	return token
}

func lote2SetupSale(t *testing.T, app *App, token string) (customerID, productID int64) {
	t.Helper()
	rec := rodada3Request(t, app.cash, http.MethodPost, "/api/cash", `{"action":"open","amount_cents":10000}`, token)
	if rec.Code != 201 {
		t.Fatalf("abrir caixa (%d): %s", rec.Code, rec.Body.String())
	}
	if _, err := app.db.Exec("INSERT INTO products(code,name,unit,price_cents,stock,active) VALUES('P1','Produto Um','UN',2500,10,1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.db.Exec("INSERT INTO customers(name) VALUES('Maria Fiado')"); err != nil {
		t.Fatal(err)
	}
	if err := app.db.QueryRow("SELECT id FROM customers WHERE name='Maria Fiado'").Scan(&customerID); err != nil {
		t.Fatal(err)
	}
	if err := app.db.QueryRow("SELECT id FROM products WHERE code='P1'").Scan(&productID); err != nil {
		t.Fatal(err)
	}
	return customerID, productID
}

func TestLote2CancelFiadoSaleReversesDebtAndStock(t *testing.T) {
	app := newRodada3TestApp(t)
	manager := lote2Manager(t, app)
	customerID, _ := lote2SetupSale(t, app, manager)
	rec := rodada3Request(t, app.sales, http.MethodPost, "/api/sales",
		fmt.Sprintf(`{"items":[{"code":"P1","quantity":2}],"customer_id":%d,"payments":[{"method":"fiado","amount_cents":5000}],"discount_cents":0}`, customerID), manager)
	if rec.Code != 201 && rec.Code != 200 {
		t.Fatalf("venda fiado (%d): %s", rec.Code, rec.Body.String())
	}
	saleID := int64(rodada3JSON(t, rec)["id"].(float64))
	var stock float64
	_ = app.db.QueryRow("SELECT stock FROM products WHERE code='P1'").Scan(&stock)
	if stock != 8 {
		t.Fatalf("estoque após venda = %v, esperado 8", stock)
	}
	rec = rodada3Request(t, app.sales, http.MethodDelete, fmt.Sprintf("/api/sales?id=%d", saleID), "", manager)
	if rec.Code != 200 {
		t.Fatalf("cancelar venda fiado (%d): %s", rec.Code, rec.Body.String())
	}
	_ = app.db.QueryRow("SELECT stock FROM products WHERE code='P1'").Scan(&stock)
	if stock != 10 {
		t.Fatalf("estoque após cancelamento = %v, esperado 10", stock)
	}
	debt, paid, err := app.creditBalance(app.db, customerID)
	if err != nil || debt-paid != 0 {
		t.Fatalf("saldo fiado após cancelamento = %d (dívida %d, pago %d, err %v), esperado 0", debt-paid, debt, paid, err)
	}
}

func TestLote2CancelSaleClosedCashBlocked(t *testing.T) {
	app := newRodada3TestApp(t)
	manager := lote2Manager(t, app)
	_, _ = lote2SetupSale(t, app, manager)
	rec := rodada3Request(t, app.sales, http.MethodPost, "/api/sales",
		`{"items":[{"code":"P1","quantity":1}],"payments":[{"method":"cash","amount_cents":2500}],"discount_cents":0}`, manager)
	if rec.Code != 201 && rec.Code != 200 {
		t.Fatalf("venda (%d): %s", rec.Code, rec.Body.String())
	}
	saleID := int64(rodada3JSON(t, rec)["id"].(float64))
	rec = rodada3Request(t, app.cash, http.MethodPost, "/api/cash", `{"action":"close","amount_cents":12500}`, manager)
	if rec.Code != 200 {
		t.Fatalf("fechar caixa (%d): %s", rec.Code, rec.Body.String())
	}
	rec = rodada3Request(t, app.sales, http.MethodDelete, fmt.Sprintf("/api/sales?id=%d", saleID), "", manager)
	if rec.Code != http.StatusConflict {
		t.Fatalf("cancelar venda de caixa fechado deveria ser 409, veio %d: %s", rec.Code, rec.Body.String())
	}
	var status string
	_ = app.db.QueryRow("SELECT status FROM sales WHERE id=?", saleID).Scan(&status)
	if status != "completed" {
		t.Fatalf("venda de caixa fechado foi alterada: %s", status)
	}
}

func TestLote2ReportDayFiadoAndCreditReceived(t *testing.T) {
	app := newRodada3TestApp(t)
	manager := lote2Manager(t, app)
	customerID, _ := lote2SetupSale(t, app, manager)
	// Venda fiado 5000 + venda dinheiro 2500
	rec := rodada3Request(t, app.sales, http.MethodPost, "/api/sales",
		fmt.Sprintf(`{"items":[{"code":"P1","quantity":2}],"customer_id":%d,"payments":[{"method":"fiado","amount_cents":5000}],"discount_cents":0}`, customerID), manager)
	if rec.Code != 201 && rec.Code != 200 {
		t.Fatalf("venda fiado (%d): %s", rec.Code, rec.Body.String())
	}
	rec = rodada3Request(t, app.sales, http.MethodPost, "/api/sales",
		`{"items":[{"code":"P1","quantity":1}],"payments":[{"method":"cash","amount_cents":2500}],"discount_cents":0}`, manager)
	if rec.Code != 201 && rec.Code != 200 {
		t.Fatalf("venda dinheiro (%d): %s", rec.Code, rec.Body.String())
	}
	// Recebimento de fiado em Pix 2000
	rec = rodada3Request(t, app.creditPayments, http.MethodPost, "/api/credit/payments",
		fmt.Sprintf(`{"customer_id":%d,"amount_cents":2000,"method":"pix"}`, customerID), manager)
	if rec.Code != 201 {
		t.Fatalf("receber fiado (%d): %s", rec.Code, rec.Body.String())
	}
	var today string
	_ = app.db.QueryRow("SELECT date('now','localtime')").Scan(&today)
	rec = rodada3Request(t, app.reportDay, http.MethodGet, "/api/reports/day?date="+today, "", manager)
	out := rodada3JSON(t, rec)
	if rec.Code != 200 {
		t.Fatalf("relatório (%d): %s", rec.Code, rec.Body.String())
	}
	// Vendido = 7500; fiado a receber = 5000; recebido = 2500 venda + 2000 fiado = 4500
	if out["total_cents"] != float64(7500) || out["fiado_cents"] != float64(5000) ||
		out["credit_payments_received_cents"] != float64(2000) || out["received_cents"] != float64(4500) {
		t.Fatalf("totais do relatório incoerentes: %s", rec.Body.String())
	}
	// Caixa: total recebido não conta fiado; fiado aparece separado
	rec = rodada3Request(t, app.cash, http.MethodGet, "/api/cash", "", manager)
	out = rodada3JSON(t, rec)
	if out["total_sales_received_cents"] != float64(2500) || out["fiado_cents"] != float64(5000) ||
		out["credit_payments_received_cents"] != float64(2000) {
		t.Fatalf("totais do caixa incoerentes: %s", rec.Body.String())
	}
	// Esperado gaveta: 10000 + 2500 dinheiro (Pix do fiado fora da gaveta)
	if out["expected_cash_cents"] != float64(12500) {
		t.Fatalf("esperado gaveta: %s", rec.Body.String())
	}
}

func TestLote2SangriaCapAndManager(t *testing.T) {
	app := newRodada3TestApp(t)
	manager := lote2Manager(t, app)
	cashier := rodada3Session(t, app, "caixa1", "cashier")
	_, _ = lote2SetupSale(t, app, manager) // abertura 10000
	// Operador sem gerente: bloqueado
	rec := rodada3Request(t, app.cashMovements, http.MethodPost, "/api/cash/movements",
		`{"type":"sangria","amount_cents":2000,"reason":"depósito"}`, cashier)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("sangria operador sem gerente deveria ser 403, veio %d: %s", rec.Code, rec.Body.String())
	}
	// Operador com credencial de gerente: ok
	rec = rodada3Request(t, app.cashMovements, http.MethodPost, "/api/cash/movements",
		`{"type":"sangria","amount_cents":2000,"reason":"depósito","manager_username":"gerente","manager_password":"gerente123"}`, cashier)
	if rec.Code != 201 {
		t.Fatalf("sangria com gerente (%d): %s", rec.Code, rec.Body.String())
	}
	// Acima do esperado em gaveta (10000-2000=8000): bloqueado mesmo gerente
	rec = rodada3Request(t, app.cashMovements, http.MethodPost, "/api/cash/movements",
		`{"type":"sangria","amount_cents":9000,"reason":"depósito"}`, manager)
	if rec.Code != http.StatusConflict {
		t.Fatalf("sangria acima da gaveta deveria ser 409, veio %d: %s", rec.Code, rec.Body.String())
	}
	// Reforço do operador continua livre
	rec = rodada3Request(t, app.cashMovements, http.MethodPost, "/api/cash/movements",
		`{"type":"reforco","amount_cents":1000,"reason":"troco"}`, cashier)
	if rec.Code != 201 {
		t.Fatalf("reforço operador (%d): %s", rec.Code, rec.Body.String())
	}
}

func TestLote2CashierDiscountNeedsManager(t *testing.T) {
	app := newRodada3TestApp(t)
	manager := lote2Manager(t, app)
	cashier := rodada3Session(t, app, "caixa2", "cashier")
	_, _ = lote2SetupSale(t, app, manager)
	// Operador com desconto sem gerente: bloqueado
	rec := rodada3Request(t, app.sales, http.MethodPost, "/api/sales",
		`{"items":[{"code":"P1","quantity":1}],"payments":[{"method":"cash","amount_cents":100}],"discount_cents":2400}`, cashier)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("desconto operador sem gerente deveria ser 403, veio %d: %s", rec.Code, rec.Body.String())
	}
	// Com credencial de gerente: ok
	rec = rodada3Request(t, app.sales, http.MethodPost, "/api/sales",
		`{"items":[{"code":"P1","quantity":1}],"payments":[{"method":"cash","amount_cents":100}],"discount_cents":2400,"manager_username":"gerente","manager_password":"gerente123"}`, cashier)
	if rec.Code != 201 && rec.Code != 200 {
		t.Fatalf("desconto com gerente (%d): %s", rec.Code, rec.Body.String())
	}
	// Gerente logado com desconto: ok sem credencial extra
	rec = rodada3Request(t, app.sales, http.MethodPost, "/api/sales",
		`{"items":[{"code":"P1","quantity":1}],"payments":[{"method":"cash","amount_cents":2000}],"discount_cents":500}`, manager)
	if rec.Code != 201 && rec.Code != 200 {
		t.Fatalf("desconto gerente logado (%d): %s", rec.Code, rec.Body.String())
	}
	// Operador sem desconto: ok
	rec = rodada3Request(t, app.sales, http.MethodPost, "/api/sales",
		`{"items":[{"code":"P1","quantity":1}],"payments":[{"method":"cash","amount_cents":2500}],"discount_cents":0}`, cashier)
	if rec.Code != 201 && rec.Code != 200 {
		t.Fatalf("venda operador sem desconto (%d): %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "gerente123") {
		t.Fatal("senha vazou na resposta")
	}
}
