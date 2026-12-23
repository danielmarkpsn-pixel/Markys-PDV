package main

import (
	"fmt"
	"net/http"
	"testing"
)

// Segunda verificação 2026-12-23: uso diário real.
func TestLote5BarcodeCollisionAndZeroSaleAndFraction(t *testing.T) {
	app := newRodada3TestApp(t)
	manager := lote2Manager(t, app)
	_, _ = lote2SetupSale(t, app, manager)
	if _, err := app.db.Exec("UPDATE products SET barcode='7891000100103' WHERE code='P1'"); err != nil {
		t.Fatal(err)
	}
	rec := rodada3Request(t, app.products, http.MethodPost, "/api/products",
		`{"code":"P2","name":"Outro","unit":"UN","price_cents":100,"cost_cents":0,"barcode":"7891000100103","stock":5,"active":true}`, manager)
	if rec.Code != 409 {
		t.Fatalf("barcode duplicado deveria 409, veio %d %s", rec.Code, rec.Body.String())
	}
	// preço zero fecha
	if _, err := app.db.Exec("INSERT INTO products(code,name,unit,price_cents,stock,active) VALUES('BRINDE','Brinde','UN',0,3,1)"); err != nil {
		t.Fatal(err)
	}
	rec = rodada3Request(t, app.sales, http.MethodPost, "/api/sales",
		`{"items":[{"code":"BRINDE","quantity":1}],"payments":[{"method":"cash","amount_cents":0}],"discount_cents":0}`, manager)
	if rec.Code != 201 && rec.Code != 200 {
		t.Fatalf("venda zero (%d): %s", rec.Code, rec.Body.String())
	}
	// fracionado UN recusado
	rec = rodada3Request(t, app.sales, http.MethodPost, "/api/sales",
		`{"items":[{"code":"P1","quantity":0.5}],"payments":[{"method":"cash","amount_cents":1250}],"discount_cents":0}`, manager)
	if rec.Code != 400 {
		t.Fatalf("fracionado UN deveria 400, veio %d %s", rec.Code, rec.Body.String())
	}
	// SKU+EAN mesmo produto consolida
	rec = rodada3Request(t, app.sales, http.MethodPost, "/api/sales",
		`{"items":[{"code":"P1","quantity":1},{"code":"7891000100103","quantity":1}],"payments":[{"method":"cash","amount_cents":5000}],"discount_cents":0}`, manager)
	if rec.Code != 201 && rec.Code != 200 {
		t.Fatalf("SKU+EAN (%d): %s", rec.Code, rec.Body.String())
	}
	var lines int
	_ = app.db.QueryRow("SELECT COUNT(*) FROM sale_items WHERE sale_id=(SELECT MAX(id) FROM sales)").Scan(&lines)
	if lines != 1 {
		t.Fatalf("SKU+EAN gerou %d linhas, esperado 1", lines)
	}
}

func TestLote5FiadoOverdueAndCashDifferencePersisted(t *testing.T) {
	app := newRodada3TestApp(t)
	manager := lote2Manager(t, app)
	customerID, _ := lote2SetupSale(t, app, manager)
	rec := rodada3Request(t, app.sales, http.MethodPost, "/api/sales",
		fmt.Sprintf(`{"items":[{"code":"P1","quantity":1}],"customer_id":%d,"payments":[{"method":"fiado","amount_cents":2500}],"discount_cents":0,"credit_due_date":"2020-01-10"}`, customerID), manager)
	if rec.Code != 201 && rec.Code != 200 {
		t.Fatalf("fiado (%d): %s", rec.Code, rec.Body.String())
	}
	rec = rodada3Request(t, app.credit, http.MethodGet, "/api/credit", "", manager)
	if rec.Code != 200 {
		t.Fatalf("credit list %d", rec.Code)
	}
	body := rec.Body.String()
	if !contains(body, `"overdue":true`) || !contains(body, "2020-01-10") {
		t.Fatalf("fiado vencido não sinalizado: %s", body)
	}
	rec = rodada3Request(t, app.cash, http.MethodPost, "/api/cash", `{"action":"close","amount_cents":9000}`, manager)
	if rec.Code != 200 {
		t.Fatalf("fechar (%d): %s", rec.Code, rec.Body.String())
	}
	var expected, diff int64
	if err := app.db.QueryRow("SELECT COALESCE(expected_amount_cents,-1),COALESCE(difference_cents,999) FROM cash_sessions ORDER BY id DESC LIMIT 1").Scan(&expected, &diff); err != nil {
		t.Fatal(err)
	}
	if expected != 10000 || diff != -1000 {
		t.Fatalf("diferença persistida esperado=%d diff=%d", expected, diff)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
