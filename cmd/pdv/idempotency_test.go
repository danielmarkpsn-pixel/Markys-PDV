package main

// Auditoria item 8: venda e pagamento de fiado sem idempotência duplicavam
// em retry/clique duplo/duas abas (confirmado no servidor real: POST
// idêntico 2x = 2 vendas, estoque baixado 2x, fiado e pagamento dobrados).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func idemRequest(handler http.HandlerFunc, target, body, token string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	if token != "" {
		req.AddCookie(&http.Cookie{Name: "markys_session", Value: token})
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

// Loja mínima: produto P1 (R$ 25, estoque 10), cliente 1, caixa aberto.
func idemSetup(t *testing.T) (*App, string) {
	t.Helper()
	app := newRodada3TestApp(t)
	cashier := rodada3Session(t, app, "caixa-idem", "cashier")
	if _, err := app.db.Exec(`INSERT INTO products(code,name,unit,price_cents,stock,active) VALUES('P1','Arroz 5kg','UN',2500,10,1);
		INSERT INTO customers(name) VALUES('Maria Fiado')`); err != nil {
		t.Fatal(err)
	}
	rec := rodada3Request(t, app.cash, http.MethodPost, "/api/cash", `{"action":"open","amount_cents":0}`, cashier)
	if rec.Code != 201 {
		t.Fatalf("abrir caixa (%d): %s", rec.Code, rec.Body.String())
	}
	return app, cashier
}

func idemCount(t *testing.T, app *App, query string) int64 {
	t.Helper()
	var n int64
	if err := app.db.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func idemStock(t *testing.T, app *App) float64 {
	t.Helper()
	var stock float64
	if err := app.db.QueryRow("SELECT stock FROM products WHERE code='P1'").Scan(&stock); err != nil {
		t.Fatal(err)
	}
	return stock
}

// Envelhece o registro automático para simular uma operação legítima igual
// feita depois da janela anti-duplo-envio.
func idemAgeAutoRecord(t *testing.T, app *App, scope string) {
	t.Helper()
	old := time.Now().Add(-idempotencyAutoWindow - time.Second).UnixMilli()
	res, err := app.db.Exec("UPDATE idempotency_keys SET created_at_ms=? WHERE scope=? AND key LIKE 'auto:%'", old, scope)
	if err != nil {
		t.Fatal(err)
	}
	if changed, _ := res.RowsAffected(); changed != 1 {
		t.Fatalf("esperava 1 registro automático em %s, envelheceu %d", scope, changed)
	}
}

func TestSaleIdempotencyKeyBodyAndHeader(t *testing.T) {
	app, cashier := idemSetup(t)
	body := `{"items":[{"code":"P1","quantity":2}],"payments":[{"method":"fiado","amount_cents":5000}],"customer_id":1,"idempotency_key":"venda-uuid-0001"}`
	first := idemRequest(app.createSale, "/api/sales", body, cashier, nil)
	if first.Code != 201 {
		t.Fatalf("primeira venda (%d): %s", first.Code, first.Body.String())
	}
	saleID := rodada3JSON(t, first)["id"]
	// Retry idêntico (campo) e retry com a chave só no header: mesma venda.
	for _, rec := range []*httptest.ResponseRecorder{
		idemRequest(app.createSale, "/api/sales", body, cashier, nil),
		idemRequest(app.createSale, "/api/sales",
			`{"items":[{"code":"P1","quantity":2}],"payments":[{"method":"fiado","amount_cents":5000}],"customer_id":1}`,
			cashier, map[string]string{"Idempotency-Key": "venda-uuid-0001"}),
	} {
		out := rodada3JSON(t, rec)
		if rec.Code != 201 || out["id"] != saleID || out["duplicate"] != true ||
			rec.Header().Get("Idempotent-Replay") != "true" {
			t.Fatalf("retry deveria devolver a venda original (%d): %s", rec.Code, rec.Body.String())
		}
	}
	if n := idemCount(t, app, "SELECT COUNT(*) FROM sales"); n != 1 {
		t.Fatalf("vendas gravadas = %d, esperava 1", n)
	}
	if stock := idemStock(t, app); stock != 8 {
		t.Fatalf("estoque = %v, esperava 8 (baixa única)", stock)
	}
	if debt := idemCount(t, app, "SELECT COALESCE(SUM(amount_cents),0) FROM credit_accounts"); debt != 5000 {
		t.Fatalf("dívida fiado = %d, esperava 5000 (sem duplicar)", debt)
	}
	// Mesma chave com dados diferentes: conflito, nada gravado.
	rec := idemRequest(app.createSale, "/api/sales",
		`{"items":[{"code":"P1","quantity":1}],"payments":[{"method":"cash","amount_cents":2500}],"idempotency_key":"venda-uuid-0001"}`,
		cashier, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("chave reusada com outros dados deveria ser 409, veio %d: %s", rec.Code, rec.Body.String())
	}
	// Chave nova, venda idêntica: venda legítima nova.
	rec = idemRequest(app.createSale, "/api/sales",
		`{"items":[{"code":"P1","quantity":2}],"payments":[{"method":"fiado","amount_cents":5000}],"customer_id":1,"idempotency_key":"venda-uuid-0002"}`,
		cashier, nil)
	if rec.Code != 201 || rodada3JSON(t, rec)["id"] == saleID {
		t.Fatalf("chave nova deveria criar outra venda (%d): %s", rec.Code, rec.Body.String())
	}
	if n := idemCount(t, app, "SELECT COUNT(*) FROM sales"); n != 2 {
		t.Fatalf("vendas gravadas = %d, esperava 2", n)
	}
	// Chave inválida e header/corpo divergentes: 400 sem gravar.
	for _, rec := range []*httptest.ResponseRecorder{
		idemRequest(app.createSale, "/api/sales",
			`{"items":[{"code":"P1","quantity":1}],"payments":[{"method":"cash","amount_cents":2500}],"idempotency_key":"curta"}`, cashier, nil),
		idemRequest(app.createSale, "/api/sales",
			`{"items":[{"code":"P1","quantity":1}],"payments":[{"method":"cash","amount_cents":2500}],"idempotency_key":"venda-uuid-0003"}`,
			cashier, map[string]string{"Idempotency-Key": "venda-uuid-9999"}),
	} {
		if rec.Code != 400 {
			t.Fatalf("chave inválida/divergente deveria ser 400, veio %d: %s", rec.Code, rec.Body.String())
		}
	}
	if n := idemCount(t, app, "SELECT COUNT(*) FROM sales"); n != 2 {
		t.Fatalf("venda com chave inválida gravou algo: total %d", n)
	}
}

func TestSaleWithoutKeyImmediateDuplicateAndLaterLegit(t *testing.T) {
	app, cashier := idemSetup(t)
	body := `{"items":[{"code":"P1","quantity":2}],"payments":[{"method":"cash","amount_cents":5000}]}`
	first := idemRequest(app.createSale, "/api/sales", body, cashier, nil)
	if first.Code != 201 {
		t.Fatalf("primeira venda (%d): %s", first.Code, first.Body.String())
	}
	// Sem chave, envio idêntico imediato (clique duplo/duas abas): repetição.
	dup := idemRequest(app.createSale, "/api/sales", body, cashier, nil)
	if dup.Code != 201 || rodada3JSON(t, dup)["id"] != rodada3JSON(t, first)["id"] ||
		rodada3JSON(t, dup)["duplicate"] != true {
		t.Fatalf("duplo envio sem chave deveria ser repetição (%d): %s", dup.Code, dup.Body.String())
	}
	if n := idemCount(t, app, "SELECT COUNT(*) FROM sales"); n != 1 {
		t.Fatalf("vendas gravadas = %d, esperava 1", n)
	}
	if stock := idemStock(t, app); stock != 8 {
		t.Fatalf("estoque = %v, esperava 8", stock)
	}
	// Passada a janela, a mesma venda é legítima (próximo cliente igual).
	idemAgeAutoRecord(t, app, "sale")
	legit := idemRequest(app.createSale, "/api/sales", body, cashier, nil)
	if legit.Code != 201 || rodada3JSON(t, legit)["id"] == rodada3JSON(t, first)["id"] {
		t.Fatalf("venda igual após a janela deveria ser nova (%d): %s", legit.Code, legit.Body.String())
	}
	if n := idemCount(t, app, "SELECT COUNT(*) FROM sales"); n != 2 {
		t.Fatalf("vendas gravadas = %d, esperava 2", n)
	}
	if stock := idemStock(t, app); stock != 6 {
		t.Fatalf("estoque = %v, esperava 6", stock)
	}
}

func TestSaleConcurrentSameKey(t *testing.T) {
	app, cashier := idemSetup(t)
	body := `{"items":[{"code":"P1","quantity":1}],"payments":[{"method":"cash","amount_cents":2500}],"idempotency_key":"venda-concorrente-1"}`
	var wg sync.WaitGroup
	codes := make([]int, 4)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = idemRequest(app.createSale, "/api/sales", body, cashier, nil).Code
		}(i)
	}
	wg.Wait()
	for _, code := range codes {
		if code != 201 {
			t.Fatalf("envio concorrente com mesma chave deveria ser 201, veio %d", code)
		}
	}
	if n := idemCount(t, app, "SELECT COUNT(*) FROM sales"); n != 1 {
		t.Fatalf("vendas gravadas = %d, esperava 1", n)
	}
	if stock := idemStock(t, app); stock != 9 {
		t.Fatalf("estoque = %v, esperava 9", stock)
	}
}

func TestCreditPaymentIdempotency(t *testing.T) {
	app, cashier := idemSetup(t)
	if _, err := app.db.Exec("INSERT INTO credit_accounts(customer_id,amount_cents) VALUES(1,8000)"); err != nil {
		t.Fatal(err)
	}
	body := `{"customer_id":1,"amount_cents":3000,"method":"cash","idempotency_key":"fiado-pag-0001"}`
	first := idemRequest(app.creditPayments, "/api/credit/payments", body, cashier, nil)
	if first.Code != 201 || rodada3JSON(t, first)["balance_cents"] != float64(5000) {
		t.Fatalf("primeiro pagamento (%d): %s", first.Code, first.Body.String())
	}
	dup := idemRequest(app.creditPayments, "/api/credit/payments", body, cashier, nil)
	out := rodada3JSON(t, dup)
	if dup.Code != 201 || out["id"] != rodada3JSON(t, first)["id"] || out["duplicate"] != true ||
		out["balance_cents"] != float64(5000) {
		t.Fatalf("retry deveria devolver o pagamento original (%d): %s", dup.Code, dup.Body.String())
	}
	if n := idemCount(t, app, "SELECT COUNT(*) FROM credit_payments"); n != 1 {
		t.Fatalf("pagamentos gravados = %d, esperava 1", n)
	}
	// Mesma chave, valor diferente: 409.
	rec := idemRequest(app.creditPayments, "/api/credit/payments",
		`{"customer_id":1,"amount_cents":1000,"method":"cash","idempotency_key":"fiado-pag-0001"}`, cashier, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("chave reusada com outro valor deveria ser 409, veio %d: %s", rec.Code, rec.Body.String())
	}
	// Pagamento que zera o saldo + retry: replay, não "sem saldo".
	full := `{"customer_id":1,"amount_cents":5000,"method":"pix","idempotency_key":"fiado-pag-0002"}`
	rec = idemRequest(app.creditPayments, "/api/credit/payments", full, cashier, nil)
	if rec.Code != 201 || rodada3JSON(t, rec)["balance_cents"] != float64(0) {
		t.Fatalf("pagamento total (%d): %s", rec.Code, rec.Body.String())
	}
	rec = idemRequest(app.creditPayments, "/api/credit/payments", full, cashier, nil)
	if rec.Code != 201 || rodada3JSON(t, rec)["duplicate"] != true {
		t.Fatalf("retry do pagamento total deveria ser replay (%d): %s", rec.Code, rec.Body.String())
	}
	if paid := idemCount(t, app, "SELECT COALESCE(SUM(amount_cents),0) FROM credit_payments"); paid != 8000 {
		t.Fatalf("total pago = %d, esperava 8000", paid)
	}
}

func TestCreditPaymentWithoutKeyImmediateDuplicateAndLaterLegit(t *testing.T) {
	app, cashier := idemSetup(t)
	if _, err := app.db.Exec("INSERT INTO credit_accounts(customer_id,amount_cents) VALUES(1,8000)"); err != nil {
		t.Fatal(err)
	}
	body := `{"customer_id":1,"amount_cents":2000,"method":"cash"}`
	first := idemRequest(app.creditPayments, "/api/credit/payments", body, cashier, nil)
	if first.Code != 201 {
		t.Fatalf("primeiro pagamento (%d): %s", first.Code, first.Body.String())
	}
	dup := idemRequest(app.creditPayments, "/api/credit/payments", body, cashier, nil)
	if dup.Code != 201 || rodada3JSON(t, dup)["duplicate"] != true {
		t.Fatalf("duplo envio sem chave deveria ser repetição (%d): %s", dup.Code, dup.Body.String())
	}
	if n := idemCount(t, app, "SELECT COUNT(*) FROM credit_payments"); n != 1 {
		t.Fatalf("pagamentos gravados = %d, esperava 1", n)
	}
	// Outra parcela igual depois da janela: legítima.
	idemAgeAutoRecord(t, app, "credit_payment")
	legit := idemRequest(app.creditPayments, "/api/credit/payments", body, cashier, nil)
	if legit.Code != 201 || rodada3JSON(t, legit)["balance_cents"] != float64(4000) {
		t.Fatalf("parcela igual após a janela deveria valer (%d): %s", legit.Code, legit.Body.String())
	}
	if n := idemCount(t, app, "SELECT COUNT(*) FROM credit_payments"); n != 2 {
		t.Fatalf("pagamentos gravados = %d, esperava 2", n)
	}
}
