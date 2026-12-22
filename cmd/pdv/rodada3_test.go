package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.com/markys-pdv/internal/licenca"
	_ "modernc.org/sqlite"
)

func newRodada3TestApp(t *testing.T) *App {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "markys-pdv.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	schema, err := assets.ReadFile("web/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	if err := migrateProductColumns(db); err != nil {
		t.Fatal(err)
	}
	if err := migrateSaleCustomerColumn(db); err != nil {
		t.Fatal(err)
	}
	if err := migrateCashTerminals(db); err != nil {
		t.Fatal(err)
	}
	if err := ensureRodada3Tables(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &App{db: db, dbPath: dbPath, masterDB: db}
}

var rodada3TokenSeq int

func rodada3Session(t *testing.T, app *App, username, role string) string {
	t.Helper()
	res, err := app.db.Exec("INSERT INTO users(username,password_hash,display_name,role,active) VALUES(?,'unused',?,?,1)", username, username, role)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	rodada3TokenSeq++
	token := fmt.Sprintf("rodada3-token-%d-%s", rodada3TokenSeq, username)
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

func rodada3Request(t *testing.T, handler http.HandlerFunc, method, target, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: "markys_session", Value: token})
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func rodada3JSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("resposta não é JSON (%d): %s", rec.Code, rec.Body.String())
	}
	return out
}

func rodada3AnchorTemp(t *testing.T) {
	t.Helper()
	original := licenseAnchorPathOverride
	licenseAnchorPathOverride = filepath.Join(t.TempDir(), "ancora.json")
	t.Cleanup(func() { licenseAnchorPathOverride = original })
}

func TestProductSearchAccentAndCode(t *testing.T) {
	app := newRodada3TestApp(t)
	if _, err := app.db.Exec(`INSERT INTO products(code,name,unit,price_cents,barcode,stock,active) VALUES
		('ACU1','Açúcar Cristal 1kg','UN',599,'7890001',20,1),
		('CAF1','Café Torrado','UN',1599,'7890002',5,1),
		('OFF1','Açúcar Mascavo','UN',799,'',3,0)`); err != nil {
		t.Fatal(err)
	}
	rec := rodada3Request(t, app.productSearch, http.MethodGet, "/api/products/search?q=acucar", "", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Açúcar Cristal") || strings.Contains(rec.Body.String(), "Mascavo") {
		t.Fatalf("busca sem acento falhou (%d): %s", rec.Code, rec.Body.String())
	}
	rec = rodada3Request(t, app.productSearch, http.MethodGet, "/api/products/search?q=7890002", "", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "CAF1") {
		t.Fatalf("busca por código de barras falhou (%d): %s", rec.Code, rec.Body.String())
	}
	rec = rodada3Request(t, app.productSearch, http.MethodGet, "/api/products/search?q=", "", "")
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("busca vazia deveria ser [] (%d): %s", rec.Code, rec.Body.String())
	}
}

func TestPixPayloadCRCAndSettings(t *testing.T) {
	// Vetor conferido fora do Go (CRC16-CCITT 0xFFFF, check "123456789"=0x29B1).
	if got := crc16CCITT("123456789"); got != 0x29B1 {
		t.Fatalf("CRC16 check value: %04X", got)
	}
	payload, err := buildPixPayload(pixSettings{Key: "loja@exemplo.com.br", Name: "Loja Exemplo", City: "Manaus"}, 12345)
	if err != nil {
		t.Fatal(err)
	}
	want := "00020101021126410014br.gov.bcb.pix0119loja@exemplo.com.br5204000053039865406123.455802BR5912LOJA EXEMPLO6006MANAUS62070503***63042B96"
	if payload != want {
		t.Fatalf("payload Pix:\n got %s\nwant %s", payload, want)
	}
	app := newRodada3TestApp(t)
	manager := rodada3Session(t, app, "gerente", "manager")
	// Sem chave: 404 claro.
	rec := rodada3Request(t, app.pixPayload, http.MethodGet, "/api/pix/payload?amount_cents=1000", "", manager)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("sem chave Pix deveria ser 404, veio %d: %s", rec.Code, rec.Body.String())
	}
	rec = rodada3Request(t, app.pixSettingsHandler, http.MethodPost, "/api/settings/pix",
		`{"pix_key":"loja@exemplo.com.br","pix_name":"Loja Exemplo","pix_city":"Manaus"}`, manager)
	if rec.Code != 200 {
		t.Fatalf("salvar Pix (%d): %s", rec.Code, rec.Body.String())
	}
	rec = rodada3Request(t, app.pixPayload, http.MethodGet, "/api/pix/payload?amount_cents=12345", "", manager)
	if rec.Code != 200 || rodada3JSON(t, rec)["payload"] != want {
		t.Fatalf("payload via API (%d): %s", rec.Code, rec.Body.String())
	}
	// Operador não altera configuração Pix.
	cashier := rodada3Session(t, app, "caixa", "cashier")
	rec = rodada3Request(t, app.pixSettingsHandler, http.MethodPost, "/api/settings/pix",
		`{"pix_key":"outra@exemplo.com","pix_name":"X","pix_city":"Y"}`, cashier)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("operador alterando Pix deveria ser 403, veio %d", rec.Code)
	}
}

// Regressão do defeito real (2026-12-20): banco lia o QR e recusava
// ("código não existe") porque a chave telefone estava sem +55.
func TestNormalizePixKeyAndLongName(t *testing.T) {
	cases := map[string]string{
		"92984749921":                          "+5592984749921",
		"(92) 98474-9921":                      "+5592984749921",
		"+55 92 98474-9921":                    "+5592984749921",
		"5592984749921":                        "+5592984749921",
		"9232321010":                           "+559232321010",
		"529.982.247-25":                       "52998224725", // CPF válido
		"11.222.333/0001-81":                   "11222333000181",
		"Loja@Exemplo.com.br":                  "loja@exemplo.com.br",
		"123E4567-E89B-12D3-A456-426614174000": "123e4567-e89b-12d3-a456-426614174000",
	}
	for in, want := range cases {
		got, err := normalizePixKey(in)
		if err != nil || got != want {
			t.Fatalf("normalizePixKey(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"123", "abcdefghij", "loja@", "11111111111"} {
		if _, err := normalizePixKey(bad); err == nil {
			t.Fatalf("normalizePixKey(%q) deveria recusar", bad)
		}
	}
	// Nome de 32 caracteres trunca em 25; chave antiga sem +55 já sai corrigida.
	payload, err := buildPixPayload(pixSettings{
		Key: "92984749921", Name: "Antonio Daniel Mesquita Marques", City: "Manaus",
	}, 1099)
	if err != nil {
		t.Fatal(err)
	}
	for _, frag := range []string{"0114+5592984749921", "540510.99", "5925ANTONIO DANIEL MESQUITA M", "6006MANAUS"} {
		if !strings.Contains(payload, frag) {
			t.Fatalf("payload sem %q: %s", frag, payload)
		}
	}
	body, sum := payload[:len(payload)-4], payload[len(payload)-4:]
	if fmt.Sprintf("%04X", crc16CCITT(body)) != sum {
		t.Fatalf("CRC não confere: %s", payload)
	}
}

func TestBackupConfigRunPruneStatus(t *testing.T) {
	app := newRodada3TestApp(t)
	manager := rodada3Session(t, app, "gerente", "manager")
	folder := filepath.Join(t.TempDir(), "backups-loja")
	rec := rodada3Request(t, app.backupConfigHandler, http.MethodPost, "/api/backup/config",
		fmt.Sprintf(`{"folder":%q,"keep":2}`, folder), manager)
	if rec.Code != 200 {
		t.Fatalf("config backup (%d): %s", rec.Code, rec.Body.String())
	}
	// Dois backups antigos + o novo: poda mantém 2.
	for _, name := range []string{"markys-pdv-backup-20200101-000000.db", "markys-pdv-backup-20200102-000000.db"} {
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, []byte("velho"), 0600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	rec = rodada3Request(t, app.backupRun, http.MethodPost, "/api/backup/run", "", manager)
	if rec.Code != 200 {
		t.Fatalf("rodar backup (%d): %s", rec.Code, rec.Body.String())
	}
	out := rodada3JSON(t, rec)
	if out["path"] == "" || out["last_backup"] == "" || out["keep"] != float64(2) {
		t.Fatalf("status do backup inesperado: %v", out)
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("poda deveria manter 2 backups, ficaram %d", len(entries))
	}
	rec = rodada3Request(t, app.backupStatus, http.MethodGet, "/api/backup/status", "", manager)
	if rec.Code != 200 || rodada3JSON(t, rec)["last_error"] != "" {
		t.Fatalf("status backup (%d): %s", rec.Code, rec.Body.String())
	}
}

func TestCashMovementsCreditAndCloseExpected(t *testing.T) {
	app := newRodada3TestApp(t)
	cashier := rodada3Session(t, app, "caixa", "cashier")
	rec := rodada3Request(t, app.cash, http.MethodPost, "/api/cash", `{"action":"open","amount_cents":10000}`, cashier)
	if rec.Code != 201 {
		t.Fatalf("abrir caixa (%d): %s", rec.Code, rec.Body.String())
	}
	sessionID := int64(rodada3JSON(t, rec)["id"].(float64))
	// Venda em dinheiro de R$ 50,00 na sessão.
	if _, err := app.db.Exec("INSERT INTO sales(sale_number,cash_session_id,status,subtotal_cents,total_cents) VALUES('MK-R3',?,'completed',5000,5000)", sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := app.db.Exec("INSERT INTO payments(sale_id,method,amount_cents) SELECT id,'cash',5000 FROM sales WHERE sale_number='MK-R3'"); err != nil {
		t.Fatal(err)
	}
	manager := lote2Manager(t, app)
	rec = rodada3Request(t, app.cashMovements, http.MethodPost, "/api/cash/movements",
		`{"type":"sangria","amount_cents":2000,"reason":"depósito"}`, manager)
	if rec.Code != 201 {
		t.Fatalf("sangria (%d): %s", rec.Code, rec.Body.String())
	}
	rec = rodada3Request(t, app.cashMovements, http.MethodPost, "/api/cash/movements",
		`{"type":"reforco","amount_cents":1000,"reason":"troco"}`, cashier)
	if rec.Code != 201 {
		t.Fatalf("reforço (%d): %s", rec.Code, rec.Body.String())
	}
	// Fiado de R$ 80,00, pagamento parcial em dinheiro de R$ 30,00 entra na gaveta.
	if _, err := app.db.Exec("INSERT INTO customers(name) VALUES('Cliente Fiado')"); err != nil {
		t.Fatal(err)
	}
	rec = rodada3Request(t, app.credit, http.MethodPost, "/api/credit",
		`{"customer_id":1,"amount_cents":8000}`, cashier)
	if rec.Code != 201 || rodada3JSON(t, rec)["balance_cents"] != float64(8000) {
		t.Fatalf("registrar fiado (%d): %s", rec.Code, rec.Body.String())
	}
	rec = rodada3Request(t, app.creditPayments, http.MethodPost, "/api/credit/payments",
		`{"customer_id":1,"amount_cents":3000,"method":"cash"}`, cashier)
	if rec.Code != 201 || rodada3JSON(t, rec)["balance_cents"] != float64(5000) {
		t.Fatalf("pagar fiado (%d): %s", rec.Code, rec.Body.String())
	}
	// Pagamento acima do saldo recusa.
	rec = rodada3Request(t, app.creditPayments, http.MethodPost, "/api/credit/payments",
		`{"customer_id":1,"amount_cents":6000,"method":"pix"}`, cashier)
	if rec.Code != http.StatusConflict {
		t.Fatalf("pagar acima do saldo deveria ser 409, veio %d", rec.Code)
	}
	// Esperado: 10000 abertura + 5000 venda + 1000 reforço − 2000 sangria + 3000 fiado.
	rec = rodada3Request(t, app.cash, http.MethodGet, "/api/cash", "", cashier)
	if rec.Code != 200 || rodada3JSON(t, rec)["expected_cash_cents"] != float64(17000) {
		t.Fatalf("esperado do caixa (%d): %s", rec.Code, rec.Body.String())
	}
	rec = rodada3Request(t, app.cash, http.MethodPost, "/api/cash", `{"action":"close","amount_cents":17000}`, cashier)
	out := rodada3JSON(t, rec)
	if rec.Code != 200 || out["difference_cents"] != float64(0) || out["backup_error"] != "" || out["backup_path"] == "" {
		t.Fatalf("fechamento com backup (%d): %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(out["backup_path"].(string)); err != nil {
		t.Fatalf("backup do fechamento não existe: %v", err)
	}
	// Saldo do fiado na listagem.
	rec = rodada3Request(t, app.credit, http.MethodGet, "/api/credit", "", cashier)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"balance_cents":5000`) {
		t.Fatalf("listar fiado (%d): %s", rec.Code, rec.Body.String())
	}
}

func TestReportDay(t *testing.T) {
	app := newRodada3TestApp(t)
	manager := rodada3Session(t, app, "gerente", "manager")
	if _, err := app.db.Exec(`INSERT INTO products(code,name,unit,price_cents,stock,active) VALUES
		('P1','Produto Um','UN',1000,50,1),('P2','Produto Baixo','UN',500,2,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := app.db.Exec("INSERT INTO sales(sale_number,status,subtotal_cents,total_cents) VALUES('MK-D1','completed',3000,3000),('MK-D2','completed',1000,1000),('MK-D3','cancelled',9999,9999)"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.db.Exec(`INSERT INTO payments(sale_id,method,amount_cents) VALUES(1,'cash',3000),(2,'pix',1000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := app.db.Exec(`INSERT INTO sale_items(sale_id,product_id,description,quantity,unit_price_cents,line_total_cents) VALUES(1,1,'Produto Um',3,1000,3000),(2,2,'Produto Baixo',2,500,1000)`); err != nil {
		t.Fatal(err)
	}
	var today string
	if err := app.db.QueryRow("SELECT date('now','localtime')").Scan(&today); err != nil {
		t.Fatal(err)
	}
	rec := rodada3Request(t, app.reportDay, http.MethodGet, "/api/reports/day?date="+today, "", manager)
	out := rodada3JSON(t, rec)
	if rec.Code != 200 || out["total_cents"] != float64(4000) || out["count"] != float64(2) || out["ticket_cents"] != float64(2000) {
		t.Fatalf("relatório do dia (%d): %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"method":"cash"`) || !strings.Contains(rec.Body.String(), "Produto Um") || !strings.Contains(rec.Body.String(), "Produto Baixo") {
		t.Fatalf("relatório incompleto: %s", rec.Body.String())
	}
}

func TestRoleAccessMiddleware(t *testing.T) {
	app := newRodada3TestApp(t)
	mux := http.NewServeMux()
	for _, path := range []string{"/api/admin/audit", "/api/admin/companies", "/api/admin/equipment", "/api/admin/backup", "/api/users", "/api/backup/run", "/api/reports/day", "/api/settings/pix", "/api/products/search", "/api/pix/payload", "/api/cash/movements", "/api/credit"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	}
	protected := app.authMiddleware(mux)
	check := func(token, path string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: "markys_session", Value: token})
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: esperado %d, veio %d", path, want, rec.Code)
		}
	}
	manager := rodada3Session(t, app, "gerente", "manager")
	cashier := rodada3Session(t, app, "caixa", "cashier")
	master := rodada3Session(t, app, "master", "admin") // empresa 0 = global_admin
	// Gerente: equipamentos/backup/usuários/relatório/Pix sim; empresas/auditoria não.
	for _, path := range []string{"/api/admin/equipment", "/api/admin/backup", "/api/users", "/api/backup/run", "/api/reports/day", "/api/settings/pix"} {
		check(manager, path, 200)
	}
	for _, path := range []string{"/api/admin/audit", "/api/admin/companies"} {
		check(manager, path, 403)
	}
	// Operador: caixa/busca/Pix payload/fiado sim; administrativo não.
	for _, path := range []string{"/api/products/search", "/api/pix/payload", "/api/cash/movements", "/api/credit"} {
		check(cashier, path, 200)
	}
	for _, path := range []string{"/api/admin/equipment", "/api/admin/audit", "/api/users", "/api/backup/run", "/api/reports/day", "/api/settings/pix"} {
		check(cashier, path, 403)
	}
	check(master, "/api/admin/audit", 200)
	check(master, "/api/admin/companies", 200)
	// Gerente não cria admin.
	rec := rodada3Request(t, app.users, http.MethodPost, "/api/users",
		`{"username":"novo","display_name":"Novo","role":"admin","password":"senha-forte-123"}`, manager)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("gerente criando admin deveria ser 403, veio %d: %s", rec.Code, rec.Body.String())
	}
}

func TestInitialSetupCreatesManagerNotMaster(t *testing.T) {
	rodada3AnchorTemp(t)
	app := newRodada3TestApp(t)
	rec := rodada3Request(t, app.authSetup, http.MethodPost, "/api/auth/setup",
		`{"store_name":"Mercadinho do Zé","display_name":"Zé Gerente","password":"senha-forte-123"}`, "")
	out := rodada3JSON(t, rec)
	if rec.Code != 201 {
		t.Fatalf("primeiro acesso (%d): %s", rec.Code, rec.Body.String())
	}
	user := out["user"].(map[string]any)
	if user["role"] != "manager" || user["global_admin"] != false || user["username"] != "gerente" {
		t.Fatalf("primeiro acesso deveria criar gerente: %v", user)
	}
	var admins int
	var storeName string
	if err := app.db.QueryRow("SELECT COUNT(*) FROM users WHERE role='admin'").Scan(&admins); err != nil || admins != 0 {
		t.Fatalf("setup não pode criar admin (admins=%d, err=%v)", admins, err)
	}
	if err := app.db.QueryRow("SELECT trade_name FROM store_settings WHERE id=1").Scan(&storeName); err != nil || storeName != "Mercadinho do Zé" {
		t.Fatalf("nome da loja não gravado: %q (%v)", storeName, err)
	}
	if st, err := ensureLicenseState(app.db, time.Now()); err != nil || st.Legacy || st.activated() {
		t.Fatalf("instalação nova deveria estar em teste de 7 dias, não legada/ativada: %+v (%v)", st, err)
	}
	// Segundo setup continua bloqueado.
	rec = rodada3Request(t, app.authSetup, http.MethodPost, "/api/auth/setup",
		`{"store_name":"Outra","display_name":"Outro","password":"senha-forte-123"}`, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("segundo setup deveria ser 409, veio %d", rec.Code)
	}
}

func TestSupportCodeCreatesMaster(t *testing.T) {
	rodada3AnchorTemp(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	original := supportCodePublicKey
	supportCodePublicKey = func() ed25519.PublicKey { return pub }
	t.Cleanup(func() { supportCodePublicKey = original })

	app := newRodada3TestApp(t)
	code, err := licenca.GerarCodigoSuporte(priv, app.machineCode(), time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"code":%q,"name":"Suporte MarKys","password":"senha-master-123"}`, code)
	rec := rodada3Request(t, app.authSupportMaster, http.MethodPost, "/api/auth/support-master", body, "")
	out := rodada3JSON(t, rec)
	if rec.Code != 200 {
		t.Fatalf("código válido deveria criar master (%d): %s", rec.Code, rec.Body.String())
	}
	user := out["user"].(map[string]any)
	if user["role"] != "admin" || user["global_admin"] != true || user["username"] != "master" {
		t.Fatalf("master inesperado: %v", user)
	}
	// Uso único: mesmo código de novo recusa.
	rec = rodada3Request(t, app.authSupportMaster, http.MethodPost, "/api/auth/support-master", body, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("reuso do código deveria ser 409, veio %d: %s", rec.Code, rec.Body.String())
	}
}

func TestSupportCodeRefusals(t *testing.T) {
	rodada3AnchorTemp(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	original := supportCodePublicKey
	supportCodePublicKey = func() ed25519.PublicKey { return pub }
	t.Cleanup(func() { supportCodePublicKey = original })

	app := newRodada3TestApp(t)
	try := func(code string) int {
		body := fmt.Sprintf(`{"code":%q,"name":"Suporte","password":"senha-master-123"}`, code)
		return rodada3Request(t, app.authSupportMaster, http.MethodPost, "/api/auth/support-master", body, "").Code
	}
	expired, err := licenca.GerarCodigoSuporte(priv, app.machineCode(), time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got := try(expired); got != http.StatusForbidden {
		t.Fatalf("código expirado: esperado 403, veio %d", got)
	}
	otherMachine, err := licenca.GerarCodigoSuporte(priv, "MK-AAAA-BBBB-CCCC", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got := try(otherMachine); got != http.StatusForbidden {
		t.Fatalf("código de outra máquina: esperado 403, veio %d", got)
	}
	valid, err := licenca.GerarCodigoSuporte(priv, app.machineCode(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	runes := []rune(valid)
	mid := len(runes) / 2
	if runes[mid] == 'A' {
		runes[mid] = 'B'
	} else {
		runes[mid] = 'A'
	}
	if got := try(string(runes)); got != http.StatusForbidden {
		t.Fatalf("código adulterado: esperado 403, veio %d", got)
	}
	// Recuperação sem código não cria master.
	rec := rodada3Request(t, app.authRecoverAdmin, http.MethodPost, "/api/auth/recover-admin",
		`{"username":"master","display_name":"Master","password":"senha-master-123"}`, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("recover sem código: esperado 403, veio %d", rec.Code)
	}
	var admins int
	if err := app.db.QueryRow("SELECT COUNT(*) FROM users WHERE role='admin'").Scan(&admins); err != nil || admins != 0 {
		t.Fatalf("nenhuma recusa pode ter criado admin (admins=%d, err=%v)", admins, err)
	}
	// Código de ativação (MKPDV-) não serve como suporte e vice-versa.
	activation, err := licenca.GerarChave(priv, licenca.Payload{CodigoMaquina: app.machineCode(), Cliente: "Loja"})
	if err != nil {
		t.Fatal(err)
	}
	if got := try(activation); got != http.StatusForbidden {
		t.Fatalf("chave de ativação como suporte: esperado 403, veio %d", got)
	}
	if _, err := licenca.ValidarChave(pub, valid, app.machineCode()); err == nil {
		t.Fatal("código de suporte não pode ativar licença")
	}
}

func TestSaleFiadoEndToEnd(t *testing.T) {
	app := newRodada3TestApp(t)
	cashier := rodada3Session(t, app, "caixa-fiado", "cashier")
	if _, err := app.db.Exec(`INSERT INTO products(code,name,unit,price_cents,stock,active) VALUES('FIA1','Arroz 5kg','UN',2500,10,1);
		INSERT INTO customers(name) VALUES('Maria Fiado')`); err != nil {
		t.Fatal(err)
	}
	rec := rodada3Request(t, app.cash, http.MethodPost, "/api/cash", `{"action":"open","amount_cents":0}`, cashier)
	if rec.Code != 201 {
		t.Fatalf("abrir caixa (%d): %s", rec.Code, rec.Body.String())
	}
	// Fiado sem cliente recusa sem gravar venda.
	rec = rodada3Request(t, app.createSale, http.MethodPost, "/api/sales",
		`{"items":[{"code":"FIA1","quantity":1}],"payments":[{"method":"fiado","amount_cents":2500}]}`, cashier)
	if rec.Code != 400 {
		t.Fatalf("fiado sem cliente deveria ser 400, veio %d: %s", rec.Code, rec.Body.String())
	}
	// Fiado com cliente: venda + pagamento fiado + dívida, tudo de uma vez.
	rec = rodada3Request(t, app.createSale, http.MethodPost, "/api/sales",
		`{"items":[{"code":"FIA1","quantity":2}],"payments":[{"method":"fiado","amount_cents":5000}],"customer_id":1,"credit_due_date":"2027-01-15"}`, cashier)
	if rec.Code != 201 {
		t.Fatalf("venda fiado (%d): %s", rec.Code, rec.Body.String())
	}
	saleID := int64(rodada3JSON(t, rec)["id"].(float64))
	var payMethod string
	var debt int64
	var stock float64
	if err := app.db.QueryRow("SELECT method FROM payments WHERE sale_id=?", saleID).Scan(&payMethod); err != nil {
		t.Fatal(err)
	}
	if err := app.db.QueryRow("SELECT COALESCE(SUM(amount_cents),0) FROM credit_accounts WHERE customer_id=1 AND sale_id=?", saleID).Scan(&debt); err != nil {
		t.Fatal(err)
	}
	if err := app.db.QueryRow("SELECT stock FROM products WHERE code='FIA1'").Scan(&stock); err != nil {
		t.Fatal(err)
	}
	var dueDate string
	if err := app.db.QueryRow("SELECT COALESCE(due_date,'') FROM credit_accounts WHERE customer_id=1 AND sale_id=?", saleID).Scan(&dueDate); err != nil {
		t.Fatal(err)
	}
	if dueDate != "2027-01-15" {
		t.Fatalf("vencimento fiado não salvo: %q", dueDate)
	}
	if payMethod != "fiado" || debt != 5000 || stock != 8 {
		t.Fatalf("fiado inconsistente: method=%s debt=%d stock=%v", payMethod, debt, stock)
	}
	// Registrar de novo pelo /api/credit (cliente antigo) não duplica a dívida.
	rec = rodada3Request(t, app.credit, http.MethodPost, "/api/credit",
		fmt.Sprintf(`{"customer_id":1,"sale_id":%d,"amount_cents":5000}`, saleID), cashier)
	if rec.Code != 200 && rec.Code != 201 {
		t.Fatalf("credit idempotente (%d): %s", rec.Code, rec.Body.String())
	}
	if err := app.db.QueryRow("SELECT COALESCE(SUM(amount_cents),0) FROM credit_accounts WHERE customer_id=1").Scan(&debt); err != nil {
		t.Fatal(err)
	}
	if debt != 5000 {
		t.Fatalf("dívida duplicada: %d", debt)
	}
	// Saldo aparece na tela Fiado.
	rec = rodada3Request(t, app.credit, http.MethodGet, "/api/credit", "", cashier)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"balance_cents":5000`) {
		t.Fatalf("saldo fiado (%d): %s", rec.Code, rec.Body.String())
	}
}
