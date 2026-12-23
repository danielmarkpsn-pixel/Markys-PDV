package main

// Rodada 3 backend: busca de produtos, Pix (config + payload EMV/BR Code),
// backup automático, sangria/reforço, relatório do dia, fiado e papéis.
//
// Papéis (roles existentes): admin (master quando global_admin, empresa 0),
// manager (gerente da loja), cashier (operador de caixa) e stockkeeper
// (estoquista). A classificação de rotas fica em routeAccess, usada pelo
// authMiddleware; os handlers repetem a checagem onde importa (defesa em
// profundidade, mesmo padrão de equipment.go/admin.go).

import (
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"example.com/markys-pdv/internal/licenca"
)

// ---------------------------------------------------------------- schema ---

func ensureRodada3Tables(db *sql.DB) error {
	if err := migratePaymentsFiado(db); err != nil {
		return err
	}
	if err := ensureIdempotencyTable(db); err != nil {
		return err
	}
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS settings(
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE IF NOT EXISTS cash_movements(
	id INTEGER PRIMARY KEY,
	cash_session_id INTEGER NOT NULL REFERENCES cash_sessions(id),
	type TEXT NOT NULL CHECK(type IN('sangria','reforco')),
	amount_cents INTEGER NOT NULL CHECK(amount_cents>0),
	reason TEXT NOT NULL DEFAULT '',
	operator_id INTEGER REFERENCES users(id),
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_cash_movements_session ON cash_movements(cash_session_id);
CREATE TABLE IF NOT EXISTS credit_accounts(
	id INTEGER PRIMARY KEY,
	customer_id INTEGER NOT NULL REFERENCES customers(id),
	sale_id INTEGER REFERENCES sales(id),
	amount_cents INTEGER NOT NULL CHECK(amount_cents>0),
	note TEXT NOT NULL DEFAULT '',
	due_date TEXT,
	created_by INTEGER REFERENCES users(id),
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_credit_accounts_customer ON credit_accounts(customer_id);
CREATE TABLE IF NOT EXISTS credit_payments(
	id INTEGER PRIMARY KEY,
	customer_id INTEGER NOT NULL REFERENCES customers(id),
	amount_cents INTEGER NOT NULL CHECK(amount_cents>0),
	method TEXT NOT NULL CHECK(method IN('cash','pix','debit','credit','voucher')),
	cash_session_id INTEGER REFERENCES cash_sessions(id),
	operator_id INTEGER REFERENCES users(id),
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_credit_payments_customer ON credit_payments(customer_id);
CREATE INDEX IF NOT EXISTS idx_credit_payments_session ON credit_payments(cash_session_id);
`)
	if err != nil {
		return err
	}
	// Bancos já instalados: vencimento opcional do fiado.
	rows, err := db.Query(`PRAGMA table_info(credit_accounts)`)
	if err != nil {
		return err
	}
	hasDue := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err == nil && name == "due_date" {
			hasDue = true
		}
	}
	rows.Close()
	if !hasDue {
		if _, err = db.Exec(`ALTER TABLE credit_accounts ADD COLUMN due_date TEXT`); err != nil {
			return err
		}
	}
	// Diferença de fechamento congelada na sessão.
	for _, col := range []string{"expected_amount_cents", "difference_cents"} {
		_, _ = db.Exec("ALTER TABLE cash_sessions ADD COLUMN " + col + " INTEGER")
	}
	// Um caixa aberto por terminal, garantido pelo banco.
	_, _ = db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_cash_one_open_per_terminal ON cash_sessions(terminal_id) WHERE status='open' AND terminal_id IS NOT NULL`)
	return nil
}

// migratePaymentsFiado: bancos antigos têm CHECK em payments sem 'fiado',
// então toda venda fiado morria com "Could not save payment". Recria a
// tabela preservando os pagamentos já gravados.
func migratePaymentsFiado(db *sql.DB) error {
	var ddl string
	err := db.QueryRow("SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='table' AND name='payments'").Scan(&ddl)
	if err != nil || ddl == "" || strings.Contains(ddl, "'fiado'") {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, stmt := range []string{
		`CREATE TABLE payments_fiado_new(id INTEGER PRIMARY KEY, sale_id INTEGER NOT NULL REFERENCES sales(id), method TEXT NOT NULL CHECK(method IN('cash','pix','debit','credit','voucher','fiado','other')), amount_cents INTEGER NOT NULL CHECK(amount_cents>=0), external_reference TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO payments_fiado_new(id,sale_id,method,amount_cents,external_reference,created_at) SELECT id,sale_id,method,amount_cents,external_reference,created_at FROM payments`,
		`DROP TABLE payments`,
		`ALTER TABLE payments_fiado_new RENAME TO payments`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ensureRodada3 prepares the new tables on demand so tenant databases created
// before this round (and restored backups) work without a separate migration.
func (a *App) ensureRodada3(w http.ResponseWriter) bool {
	if err := ensureRodada3Tables(a.db); err != nil {
		http.Error(w, "Não foi possível preparar os recursos da rodada 3", 500)
		return false
	}
	return true
}

func (a *App) getSetting(key string) string {
	var value string
	if err := a.db.QueryRow("SELECT value FROM settings WHERE key=?", key).Scan(&value); err != nil {
		return ""
	}
	return value
}

func (a *App) setSetting(key, value string) error {
	_, err := a.db.Exec(`INSERT INTO settings(key,value,updated_at) VALUES(?,?,CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=CURRENT_TIMESTAMP`, key, value)
	return err
}

// ---------------------------------------------------------------- papéis ---

type accessLevel int

const (
	accessAnyAuth      accessLevel = iota // qualquer usuário logado (filtrado por papel no middleware)
	accessManagerAdmin                    // gerente da loja ou administrador
	accessAdmin                           // administrador (da loja ou master)
	accessMaster                          // somente administrador master (global_admin)
)

// routeAccess classifica as rotas administrativas. O restante segue as
// allowlists de cashier/stockkeeper no authMiddleware.
func routeAccess(path string) accessLevel {
	switch {
	case path == "/api/admin/audit",
		strings.HasPrefix(path, "/api/admin/companies"),
		path == "/api/admin/machine/release":
		// Empresas, auditoria completa e máquina: só o master.
		// Licença: /api/license/activate é isenta no middleware (precisa
		// funcionar com o teste vencido) e exige master no handler,
		// salvo instalação sem nenhum usuário ainda.
		return accessMaster
	case path == "/api/admin/backup/restore":
		// Restaurar sobrescreve o banco inteiro: fica com administrador.
		return accessAdmin
	case path == "/api/admin/equipment",
		path == "/api/admin/backup",
		path == "/api/admin/cash-report",
		path == "/api/users" || strings.HasPrefix(path, "/api/users/"),
		strings.HasPrefix(path, "/api/backup/"),
		path == "/api/settings/pix",
		path == "/api/reports/day":
		// Gerente da loja: equipamentos, backup, usuários da loja
		// (sem criar/conceder admin — checado nos handlers), Pix e relatório.
		return accessManagerAdmin
	case strings.HasPrefix(path, "/api/admin/"):
		return accessAdmin
	default:
		return accessAnyAuth
	}
}

func (a *App) requireManagerAdmin(w http.ResponseWriter, r *http.Request) *authUser {
	u := a.currentUser(r)
	if u == nil || (u.Role != "admin" && u.Role != "manager") {
		http.Error(w, "Acesso negado", http.StatusForbidden)
		return nil
	}
	return u
}

// ------------------------------------------------------- busca de produto ---

var accentFold = map[rune]rune{
	'á': 'a', 'à': 'a', 'â': 'a', 'ã': 'a', 'ä': 'a', 'å': 'a',
	'é': 'e', 'è': 'e', 'ê': 'e', 'ë': 'e',
	'í': 'i', 'ì': 'i', 'î': 'i', 'ï': 'i',
	'ó': 'o', 'ò': 'o', 'ô': 'o', 'õ': 'o', 'ö': 'o',
	'ú': 'u', 'ù': 'u', 'û': 'u', 'ü': 'u',
	'ç': 'c', 'ñ': 'n', 'ý': 'y', 'ÿ': 'y',
}

// normalizeSearch lowercases and strips accents so "acucar" finds "Açúcar".
func normalizeSearch(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.Is(unicode.Mn, r) { // combining accent (forma decomposta)
			continue
		}
		if folded, ok := accentFold[r]; ok {
			r = folded
		}
		b.WriteRune(r)
	}
	return b.String()
}

// GET /api/products/search?q= — até 10 produtos ativos por nome parcial
// (sem acento), código ou código de barras. Catálogo local de PDV é pequeno;
// a varredura em Go garante o casamento sem acento que o LIKE do SQLite
// não faz. Código/barcode exato vem primeiro.
func (a *App) productSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "Método não permitido", 405)
		return
	}
	type hit struct {
		ID      int64   `json:"id"`
		Name    string  `json:"name"`
		Code    string  `json:"code"`
		Barcode string  `json:"barcode"`
		Price   int64   `json:"price_cents"`
		Stock   float64 `json:"stock"`
		score   int
	}
	q := normalizeSearch(r.URL.Query().Get("q"))
	out := []hit{}
	if q == "" {
		jsonOut(w, 200, out)
		return
	}
	rows, err := a.db.Query(`SELECT id,name,code,barcode,price_cents,stock FROM products WHERE active=1`)
	if err != nil {
		http.Error(w, "Não foi possível buscar produtos", 500)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var h hit
		if err := rows.Scan(&h.ID, &h.Name, &h.Code, &h.Barcode, &h.Price, &h.Stock); err != nil {
			http.Error(w, "Erro ao ler produtos", 500)
			return
		}
		name, code, barcode := normalizeSearch(h.Name), normalizeSearch(h.Code), normalizeSearch(h.Barcode)
		switch {
		case code == q || (barcode != "" && barcode == q):
			h.score = 0
		case strings.HasPrefix(code, q) || (barcode != "" && strings.HasPrefix(barcode, q)):
			h.score = 1
		case strings.HasPrefix(name, q):
			h.score = 2
		case strings.Contains(name, q):
			h.score = 3
		case strings.Contains(code, q) || (barcode != "" && strings.Contains(barcode, q)):
			h.score = 4
		default:
			continue
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "Erro ao ler produtos", 500)
		return
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score < out[j].score
		}
		return normalizeSearch(out[i].Name) < normalizeSearch(out[j].Name)
	})
	if len(out) > 10 {
		out = out[:10]
	}
	jsonOut(w, 200, out)
}

// ------------------------------------------------------------------- Pix ---

type pixSettings struct {
	Key  string `json:"pix_key"`
	Name string `json:"pix_name"`
	City string `json:"pix_city"`
}

func (a *App) pixConfig() pixSettings {
	return pixSettings{
		Key:  a.getSetting("pix_key"),
		Name: a.getSetting("pix_name"),
		City: a.getSetting("pix_city"),
	}
}

// GET/POST /api/settings/pix — começa vazio; POST com chave vazia limpa.
func (a *App) pixSettingsHandler(w http.ResponseWriter, r *http.Request) {
	if a.requireManagerAdmin(w, r) == nil {
		return
	}
	if !a.ensureRodada3(w) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		jsonOut(w, 200, a.pixConfig())
	case http.MethodPost:
		var req pixSettings
		if !decodeJSON(w, r, &req) {
			return
		}
		req.Name = strings.TrimSpace(req.Name)
		req.City = strings.TrimSpace(req.City)
		if strings.TrimSpace(req.Key) != "" {
			normalized, err := normalizePixKey(req.Key)
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			req.Key = normalized
		} else {
			req.Key = ""
		}
		if len([]rune(req.Name)) > 60 || len([]rune(req.City)) > 40 {
			http.Error(w, "Nome ou cidade acima do limite", 400)
			return
		}
		if req.Key != "" && (req.Name == "" || req.City == "") {
			http.Error(w, "Informe nome do recebedor e cidade para gerar o QR Pix", 400)
			return
		}
		for key, value := range map[string]string{"pix_key": req.Key, "pix_name": req.Name, "pix_city": req.City} {
			if err := a.setSetting(key, value); err != nil {
				http.Error(w, "Não foi possível salvar a configuração Pix", 500)
				return
			}
		}
		a.writeAudit(requestUserID(a, r), "pix_settings_updated", "settings", "pix", "Configuração Pix atualizada")
		jsonOut(w, 200, a.pixConfig())
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Método não permitido", 405)
	}
}

// normalizePixKey deixa a chave no formato exato que o Pix (DICT) conhece.
// Sem isso o banco lê o QR e recusa ("código não existe"): telefone precisa
// de +55, CPF/CNPJ só dígitos, e-mail minúsculo. Aceita o que o lojista
// digita: "(92) 98474-9921", "92984749921", "123.456.789-09" etc.
func normalizePixKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", errors.New("Chave Pix vazia")
	}
	if len(key) > 77 {
		return "", errors.New("Chave Pix inválida (máximo 77 caracteres)")
	}
	// E-mail
	if strings.Contains(key, "@") {
		key = strings.ToLower(strings.ReplaceAll(key, " ", ""))
		parts := strings.Split(key, "@")
		if len(parts) != 2 || parts[0] == "" || !strings.Contains(parts[1], ".") {
			return "", errors.New("E-mail da chave Pix inválido — confira e tente de novo")
		}
		return key, nil
	}
	// Chave aleatória (EVP): UUID
	if len(key) == 36 && strings.Count(key, "-") == 4 {
		return strings.ToLower(key), nil
	}
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, key)
	onlyDigitsAndPunct := strings.Trim(key, "0123456789+().- /") == ""
	if !onlyDigitsAndPunct {
		return "", errors.New("Chave Pix não reconhecida — use CPF, CNPJ, e-mail, telefone com DDD ou chave aleatória")
	}
	switch {
	case len(digits) == 14: // CNPJ
		return digits, nil
	case len(digits) == 13 && strings.HasPrefix(digits, "55"): // telefone já com país
		return "+" + digits, nil
	case len(digits) == 12 && strings.HasPrefix(digits, "55"):
		return "+" + digits, nil
	case len(digits) == 11 && validCPF(digits):
		return digits, nil
	case len(digits) == 11 && digits[2] == '9': // celular com DDD, sem +55
		return "+55" + digits, nil
	case len(digits) == 10: // fixo com DDD, sem +55
		return "+55" + digits, nil
	case len(digits) == 11: // 11 dígitos que não é CPF válido nem celular
		return "", errors.New("Chave Pix inválida — se for telefone, confira o DDD e o 9; se for CPF, confira os números")
	default:
		return "", errors.New("Chave Pix inválida — use CPF, CNPJ, e-mail, telefone com DDD ou chave aleatória")
	}
}

func validCPF(d string) bool {
	if len(d) != 11 {
		return false
	}
	same := true
	for i := 1; i < 11; i++ {
		if d[i] != d[0] {
			same = false
		}
	}
	if same {
		return false
	}
	for _, n := range []int{9, 10} {
		sum := 0
		for i := 0; i < n; i++ {
			sum += int(d[i]-'0') * (n + 1 - i)
		}
		if (sum*10)%11%10 != int(d[n]-'0') {
			return false
		}
	}
	return true
}

// pixField monta um campo EMV: id(2) + tamanho(2) + valor.
func pixField(id int, value string) string {
	return fmt.Sprintf("%02d%02d%s", id, len(value), value)
}

// pixSanitize deixa nome/cidade no formato aceito pelos bancos: maiúsculas,
// sem acento, só letras/números/espaço, truncado no limite do BR Code.
func pixSanitize(s string, maxRunes int) string {
	var b strings.Builder
	lastSpace := true // também apara espaço inicial
	for _, r := range normalizeSearch(s) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(unicode.ToUpper(r))
			lastSpace = false
		case r == ' ' && !lastSpace:
			b.WriteRune(' ')
			lastSpace = true
		}
	}
	out := []rune(strings.TrimSpace(b.String()))
	if len(out) > maxRunes {
		out = out[:maxRunes]
	}
	return strings.TrimSpace(string(out))
}

// crc16CCITT é o CRC do BR Code: polinômio 0x1021, inicial 0xFFFF.
func crc16CCITT(s string) uint16 {
	crc := uint16(0xFFFF)
	for i := 0; i < len(s); i++ {
		crc ^= uint16(s[i]) << 8
		for bit := 0; bit < 8; bit++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// buildPixPayload gera o payload EMV/BR Code estático. amountCents<=0 omite
// o valor (pagador digita). txid fixo "***" (sem identificador de transação).
func buildPixPayload(cfg pixSettings, amountCents int64) (string, error) {
	if strings.TrimSpace(cfg.Key) == "" {
		return "", errors.New("Pix não configurado: cadastre a chave Pix nas configurações")
	}
	// Normaliza também na geração: configuração salva antes desta correção
	// (ex.: telefone sem +55) passa a gerar QR válido sem recadastrar.
	key, err := normalizePixKey(cfg.Key)
	if err != nil {
		return "", err
	}
	name := pixSanitize(cfg.Name, 25)
	city := pixSanitize(cfg.City, 15)
	if name == "" || city == "" {
		return "", errors.New("Pix incompleto: informe nome do recebedor e cidade nas configurações")
	}
	merchant := pixField(0, "br.gov.bcb.pix") + pixField(1, key)
	payload := pixField(0, "01") +
		pixField(1, "11") + // QR estático reutilizável
		pixField(26, merchant) +
		pixField(52, "0000") +
		pixField(53, "986") // BRL
	if amountCents > 0 {
		payload += pixField(54, fmt.Sprintf("%d.%02d", amountCents/100, amountCents%100))
	}
	payload += pixField(58, "BR") +
		pixField(59, name) +
		pixField(60, city) +
		pixField(62, pixField(5, "***")) +
		"6304"
	return payload + fmt.Sprintf("%04X", crc16CCITT(payload)), nil
}

// GET /api/pix/payload?amount_cents= — payload pronto para o front desenhar
// o QR (cópia e cola). Sem chave configurada: 404 com erro claro.
func (a *App) pixPayload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "Método não permitido", 405)
		return
	}
	if !a.ensureRodada3(w) {
		return
	}
	var amount int64
	if raw := strings.TrimSpace(r.URL.Query().Get("amount_cents")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 || v > 1000000000000 {
			http.Error(w, "Valor inválido", 400)
			return
		}
		amount = v
	}
	payload, err := buildPixPayload(a.pixConfig(), amount)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	jsonOut(w, 200, map[string]any{"payload": payload, "amount_cents": amount})
}

// ---------------------------------------------------------------- backup ---

const backupFilePrefix = "markys-pdv-backup-"

type backupConfig struct {
	Folder string `json:"folder"`
	Keep   int    `json:"keep"`
}

func (a *App) backupConfig() backupConfig {
	cfg := backupConfig{Folder: a.getSetting("backup_folder"), Keep: 10}
	if raw := a.getSetting("backup_keep"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 1 && v <= 365 {
			cfg.Keep = v
		}
	}
	if strings.TrimSpace(cfg.Folder) == "" && a.dbPath != "" && a.dbPath != ":memory:" {
		cfg.Folder = filepath.Join(filepath.Dir(a.dbPath), "backups")
	}
	return cfg
}

// runBackup gera cópia consistente (VACUUM INTO, mesmo mecanismo do
// databaseBackup de download), poda as antigas além de Keep e registra o
// resultado em settings para o /api/backup/status. Erro é devolvido e
// também gravado em backup_last_error; quem chama no fechamento do caixa
// não trava o fechamento por causa disso.
func (a *App) runBackup() (string, int, error) {
	fail := func(err error) (string, int, error) {
		_ = a.setSetting("backup_last_error", err.Error())
		return "", 0, err
	}
	if err := ensureRodada3Tables(a.db); err != nil {
		return fail(err)
	}
	if strings.TrimSpace(a.dbPath) == "" || a.dbPath == ":memory:" {
		return fail(errors.New("Backup não disponível para banco em memória"))
	}
	cfg := a.backupConfig()
	if err := os.MkdirAll(cfg.Folder, 0750); err != nil {
		return fail(fmt.Errorf("não foi possível preparar a pasta de backup: %w", err))
	}
	name := fmt.Sprintf("%s%s.db", backupFilePrefix, time.Now().Format("20060102-150405"))
	path := filepath.Join(cfg.Folder, name)
	if _, err := os.Stat(path); err == nil { // dois backups no mesmo segundo
		path = filepath.Join(cfg.Folder, fmt.Sprintf("%s%s-%d.db", backupFilePrefix, time.Now().Format("20060102-150405"), time.Now().UnixNano()))
	}
	if _, err := a.db.Exec("VACUUM INTO ?", path); err != nil {
		return fail(fmt.Errorf("não foi possível gerar backup consistente do SQLite: %w", err))
	}
	pruned := pruneBackups(cfg.Folder, cfg.Keep)
	_ = a.setSetting("backup_last_at", time.Now().Format(time.RFC3339))
	_ = a.setSetting("backup_last_path", path)
	_ = a.setSetting("backup_last_error", "")
	return path, pruned, nil
}

// pruneBackups apaga os backups nossos mais antigos além de keep. Só mexe
// em arquivos markys-pdv-backup-*.db da pasta configurada.
func pruneBackups(folder string, keep int) int {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return 0
	}
	type file struct {
		path string
		mod  time.Time
	}
	files := []file{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), backupFilePrefix) || !strings.HasSuffix(e.Name(), ".db") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, file{filepath.Join(folder, e.Name()), info.ModTime()})
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].mod.Equal(files[j].mod) {
			return files[i].mod.After(files[j].mod)
		}
		return files[i].path > files[j].path
	})
	pruned := 0
	for i, f := range files {
		if i < keep {
			continue
		}
		if err := os.Remove(f.path); err == nil {
			pruned++
		}
	}
	return pruned
}

func (a *App) backupStatusPayload() map[string]any {
	cfg := a.backupConfig()
	return map[string]any{
		"last_backup": a.getSetting("backup_last_at"),
		"last_path":   a.getSetting("backup_last_path"),
		"last_error":  a.getSetting("backup_last_error"),
		"folder":      cfg.Folder,
		"keep":        cfg.Keep,
	}
}

// POST /api/backup/run
func (a *App) backupRun(w http.ResponseWriter, r *http.Request) {
	u := a.requireManagerAdmin(w, r)
	if u == nil {
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Método não permitido", 405)
		return
	}
	path, pruned, err := a.runBackup()
	if err != nil {
		http.Error(w, "Backup falhou: "+err.Error(), 500)
		return
	}
	a.writeAudit(u.ID, "database_backup_created", "database", filepath.Base(path), "Backup automático/manual gravado em "+path)
	out := a.backupStatusPayload()
	out["ok"] = true
	out["path"] = path
	out["pruned"] = pruned
	jsonOut(w, 200, out)
}

// GET /api/backup/status
func (a *App) backupStatus(w http.ResponseWriter, r *http.Request) {
	if a.requireManagerAdmin(w, r) == nil {
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "Método não permitido", 405)
		return
	}
	if !a.ensureRodada3(w) {
		return
	}
	jsonOut(w, 200, a.backupStatusPayload())
}

// POST /api/backup/config {folder, keep} — pasta relativa é resolvida ao
// lado do banco; a pasta é criada para validar que dá para gravar nela.
func (a *App) backupConfigHandler(w http.ResponseWriter, r *http.Request) {
	u := a.requireManagerAdmin(w, r)
	if u == nil {
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Método não permitido", 405)
		return
	}
	if !a.ensureRodada3(w) {
		return
	}
	var req backupConfig
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Folder = strings.TrimSpace(req.Folder)
	if req.Folder == "" || len(req.Folder) > 500 {
		http.Error(w, "Informe a pasta de backup (até 500 caracteres)", 400)
		return
	}
	if req.Keep < 1 || req.Keep > 365 {
		http.Error(w, "Quantidade a manter deve ser de 1 a 365", 400)
		return
	}
	folder := req.Folder
	if !filepath.IsAbs(folder) && a.dbPath != "" && a.dbPath != ":memory:" {
		folder = filepath.Join(filepath.Dir(a.dbPath), folder)
	}
	if abs, err := filepath.Abs(folder); err == nil {
		folder = abs
	}
	if err := os.MkdirAll(folder, 0750); err != nil {
		http.Error(w, "Não foi possível criar/acessar a pasta de backup", 400)
		return
	}
	if err := a.setSetting("backup_folder", folder); err != nil {
		http.Error(w, "Não foi possível salvar a configuração de backup", 500)
		return
	}
	if err := a.setSetting("backup_keep", strconv.Itoa(req.Keep)); err != nil {
		http.Error(w, "Não foi possível salvar a configuração de backup", 500)
		return
	}
	a.writeAudit(u.ID, "backup_config_updated", "settings", "backup", fmt.Sprintf("Backup em %s, manter %d", folder, req.Keep))
	jsonOut(w, 200, a.backupStatusPayload())
}

// ------------------------------------------------------- sangria/reforço ---

type cashMovement struct {
	ID            int64  `json:"id"`
	CashSessionID int64  `json:"cash_session_id"`
	Type          string `json:"type"` // sangria | reforco
	Amount        int64  `json:"amount_cents"`
	Reason        string `json:"reason"`
	OperatorID    int64  `json:"operator_id"`
	OperatorName  string `json:"operator_name"`
	CreatedAt     string `json:"created_at"`
}

// cashMovementTotals soma sangrias/reforços e o fiado recebido em dinheiro
// na sessão. Esperado em gaveta =
// abertura + vendas em dinheiro + reforços − sangrias + fiado em dinheiro.
func cashMovementTotals(db interface {
	QueryRow(query string, args ...any) *sql.Row
}, sessionID int64) (sangria, reforco, creditCash int64, err error) {
	err = db.QueryRow(`SELECT
		COALESCE(SUM(CASE WHEN type='sangria' THEN amount_cents ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN type='reforco' THEN amount_cents ELSE 0 END),0)
		FROM cash_movements WHERE cash_session_id=?`, sessionID).Scan(&sangria, &reforco)
	if err != nil {
		return 0, 0, 0, err
	}
	err = db.QueryRow(`SELECT COALESCE(SUM(amount_cents),0) FROM credit_payments
		WHERE cash_session_id=? AND method='cash'`, sessionID).Scan(&creditCash)
	return sangria, reforco, creditCash, err
}

func (a *App) openCashSessionID(terminalID int64) (int64, error) {
	var id int64
	err := a.db.QueryRow(`SELECT id FROM cash_sessions WHERE status='open' AND terminal_id=? ORDER BY id DESC LIMIT 1`, terminalID).Scan(&id)
	return id, err
}

// POST/GET /api/cash/movements — POST exige caixa aberto neste terminal;
// GET lista a sessão aberta (ou ?session_id=), mais recentes primeiro.
func (a *App) cashMovements(w http.ResponseWriter, r *http.Request) {
	if !a.ensureRodada3(w) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		var sessionID int64
		if raw := strings.TrimSpace(r.URL.Query().Get("session_id")); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || v <= 0 {
				http.Error(w, "Sessão inválida", 400)
				return
			}
			sessionID = v
		} else {
			terminalID, _, err := resolveCashTerminal(a.db, terminalKey(r))
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			sessionID, err = a.openCashSessionID(terminalID)
			if errors.Is(err, sql.ErrNoRows) {
				jsonOut(w, 200, []cashMovement{})
				return
			}
			if err != nil {
				http.Error(w, "Erro ao consultar caixa", 500)
				return
			}
		}
		rows, err := a.db.Query(`SELECT m.id,m.cash_session_id,m.type,m.amount_cents,m.reason,COALESCE(m.operator_id,0),COALESCE(u.display_name,''),m.created_at
			FROM cash_movements m LEFT JOIN users u ON u.id=m.operator_id
			WHERE m.cash_session_id=? ORDER BY m.id DESC LIMIT 200`, sessionID)
		if err != nil {
			http.Error(w, "Não foi possível consultar movimentações", 500)
			return
		}
		defer rows.Close()
		out := []cashMovement{}
		for rows.Next() {
			var m cashMovement
			if err := rows.Scan(&m.ID, &m.CashSessionID, &m.Type, &m.Amount, &m.Reason, &m.OperatorID, &m.OperatorName, &m.CreatedAt); err != nil {
				http.Error(w, "Erro ao ler movimentações", 500)
				return
			}
			out = append(out, m)
		}
		if err := rows.Err(); err != nil {
			http.Error(w, "Erro ao ler movimentações", 500)
			return
		}
		jsonOut(w, 200, out)
	case http.MethodPost:
		var req struct {
			Type            string `json:"type"`
			Amount          int64  `json:"amount_cents"`
			Reason          string `json:"reason"`
			ManagerUsername string `json:"manager_username"`
			ManagerPassword string `json:"manager_password"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		req.Type = strings.TrimSpace(req.Type)
		req.Reason = strings.TrimSpace(req.Reason)
		if req.Type != "sangria" && req.Type != "reforco" {
			http.Error(w, "Tipo inválido: use sangria ou reforco", 400)
			return
		}
		if req.Amount <= 0 || req.Amount > 1000000000000 {
			http.Error(w, "Valor inválido", 400)
			return
		}
		if req.Reason == "" || len(req.Reason) > 500 {
			http.Error(w, "Informe o motivo (até 500 caracteres)", 400)
			return
		}
		terminalID, _, err := resolveCashTerminal(a.db, terminalKey(r))
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		sessionID, err := a.openCashSessionID(terminalID)
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "Abra o caixa antes de registrar sangria/reforço", 409)
			return
		}
		if err != nil {
			http.Error(w, "Erro ao consultar caixa", 500)
			return
		}
		userID := requestUserID(a, r)
		// Manager conferido antes da transação (consulta a.db).
		managerOK := true
		if req.Type == "sangria" {
			u := a.currentUser(r)
			if u == nil || !isManagerRole(u.Role) {
				if _, ok := a.verifyManagerCredentials(req.ManagerUsername, req.ManagerPassword); !ok {
					managerOK = false
				}
			}
		}
		if !managerOK {
			http.Error(w, "Sangria exige autorização de gerente", 403)
			return
		}
		tx, err := a.db.Begin()
		if err != nil {
			http.Error(w, "Erro ao registrar movimentação", 500)
			return
		}
		defer tx.Rollback()
		// Recheck dentro da transação: caixa pode ter fechado no meio.
		{
			var stillOpen int
			if err := tx.QueryRow("SELECT COUNT(*) FROM cash_sessions WHERE id=? AND status='open'", sessionID).Scan(&stillOpen); err != nil || stillOpen == 0 {
				http.Error(w, "O caixa foi fechado; abra um novo caixa", 409)
				return
			}
		}
		if req.Type == "sangria" {
			// Teto dentro da transação: nunca acima do esperado.
			var opening int64
			if err := tx.QueryRow("SELECT opening_amount_cents FROM cash_sessions WHERE id=?", sessionID).Scan(&opening); err != nil {
				http.Error(w, "Erro ao consultar caixa", 500)
				return
			}
			totals, err := cashPaymentTotals(tx, sessionID)
			if err != nil {
				http.Error(w, "Erro ao calcular caixa", 500)
				return
			}
			sangriaSoFar, reforcoSoFar, creditCash, err := cashMovementTotals(tx, sessionID)
			if err != nil {
				http.Error(w, "Erro ao calcular caixa", 500)
				return
			}
			expected := opening + totals["cash"] + reforcoSoFar - sangriaSoFar + creditCash
			if req.Amount > expected {
				http.Error(w, "Sangria maior que o dinheiro esperado na gaveta", 409)
				return
			}
		}
		res, err := tx.Exec(`INSERT INTO cash_movements(cash_session_id,type,amount_cents,reason,operator_id) VALUES(?,?,?,?,?)`,
			sessionID, req.Type, req.Amount, req.Reason, nullableUserID(userID))
		if err != nil {
			http.Error(w, "Não foi possível registrar a movimentação", 500)
			return
		}
		id, err := res.LastInsertId()
		if err != nil {
			http.Error(w, "Não foi possível identificar a movimentação", 500)
			return
		}
		if err := tx.Commit(); err != nil {
			http.Error(w, "Não foi possível confirmar a movimentação", 500)
			return
		}
		a.writeAudit(userID, "cash_"+req.Type, "cash_session", strconv.FormatInt(sessionID, 10),
			fmt.Sprintf("%s de %d centavos: %s", req.Type, req.Amount, req.Reason))
		jsonOut(w, 201, cashMovement{ID: id, CashSessionID: sessionID, Type: req.Type, Amount: req.Amount, Reason: req.Reason, OperatorID: userID})
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Método não permitido", 405)
	}
}

// ---------------------------------------------------------- relatório dia ---

// GET /api/reports/day?date=YYYY-MM-DD&low=5 — vendas concluídas do dia
// (data local; created_at é UTC no banco, por isso 'localtime').
func (a *App) reportDay(w http.ResponseWriter, r *http.Request) {
	if a.requireManagerAdmin(w, r) == nil {
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "Método não permitido", 405)
		return
	}
	date := strings.TrimSpace(r.URL.Query().Get("date"))
	if date == "" {
		date = time.Now().Format("2006-01-02")
	}
	if _, err := time.Parse("2006-01-02", date); err != nil {
		http.Error(w, "Data inválida (use AAAA-MM-DD)", 400)
		return
	}
	low := 5.0
	if raw := strings.TrimSpace(r.URL.Query().Get("low")); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || v < 0 || v > 1e7 {
			http.Error(w, "Limite de estoque baixo inválido", 400)
			return
		}
		low = v
	}
	var total, count int64
	err := a.db.QueryRow(`SELECT COALESCE(SUM(total_cents),0),COUNT(*) FROM sales
		WHERE status='completed' AND date(created_at,'localtime')=date(?)`, date).Scan(&total, &count)
	if err != nil {
		http.Error(w, "Não foi possível gerar o relatório do dia", 500)
		return
	}
	var ticket int64
	if count > 0 {
		ticket = (total + count/2) / count
	}
	type methodTotal struct {
		Method string `json:"method"`
		Total  int64  `json:"total_cents"`
		Count  int64  `json:"count"`
	}
	byMethod := []methodTotal{}
	rows, err := a.db.Query(`SELECT p.method,COALESCE(SUM(p.amount_cents),0),COUNT(DISTINCT p.sale_id)
		FROM payments p JOIN sales s ON s.id=p.sale_id
		WHERE s.status='completed' AND date(s.created_at,'localtime')=date(?)
		GROUP BY p.method ORDER BY SUM(p.amount_cents) DESC`, date)
	if err != nil {
		http.Error(w, "Não foi possível gerar o relatório do dia", 500)
		return
	}
	for rows.Next() {
		var m methodTotal
		if err := rows.Scan(&m.Method, &m.Total, &m.Count); err != nil {
			rows.Close()
			http.Error(w, "Erro ao ler pagamentos do dia", 500)
			return
		}
		byMethod = append(byMethod, m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		http.Error(w, "Erro ao ler pagamentos do dia", 500)
		return
	}
	rows.Close()

	type topProduct struct {
		Name string  `json:"name"`
		Qty  float64 `json:"qty"`
	}
	var top *topProduct
	var topName string
	var topQty float64
	err = a.db.QueryRow(`SELECT i.description,COALESCE(SUM(i.quantity),0)
		FROM sale_items i JOIN sales s ON s.id=i.sale_id
		WHERE s.status='completed' AND date(s.created_at,'localtime')=date(?)
		GROUP BY i.product_id,i.description ORDER BY SUM(i.quantity) DESC LIMIT 1`, date).Scan(&topName, &topQty)
	if err == nil {
		top = &topProduct{Name: topName, Qty: topQty}
	} else if !errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "Não foi possível gerar o relatório do dia", 500)
		return
	}

	type lowStock struct {
		Name  string  `json:"name"`
		Code  string  `json:"code"`
		Stock float64 `json:"stock"`
	}
	lowOut := []lowStock{}
	lrows, err := a.db.Query(`SELECT name,code,stock FROM products
		WHERE active=1 AND stock<=? ORDER BY stock ASC,name COLLATE NOCASE LIMIT 10`, low)
	if err != nil {
		http.Error(w, "Não foi possível gerar o relatório do dia", 500)
		return
	}
	defer lrows.Close()
	for lrows.Next() {
		var item lowStock
		if err := lrows.Scan(&item.Name, &item.Code, &item.Stock); err != nil {
			http.Error(w, "Erro ao ler estoque baixo", 500)
			return
		}
		lowOut = append(lowOut, item)
	}
	if err := lrows.Err(); err != nil {
		http.Error(w, "Erro ao ler estoque baixo", 500)
		return
	}
	// Fiado vendido é a receber, não dinheiro que entrou. Recebido do
	// dia = vendas sem fiado + recebimentos de fiado do dia.
	var fiadoTotal, creditReceived int64
	_ = a.db.QueryRow(`SELECT COALESCE(SUM(p.amount_cents),0) FROM payments p JOIN sales s ON s.id=p.sale_id
		WHERE s.status='completed' AND p.method='fiado' AND date(s.created_at,'localtime')=date(?)`, date).Scan(&fiadoTotal)
	_ = a.db.QueryRow(`SELECT COALESCE(SUM(amount_cents),0) FROM credit_payments
		WHERE date(created_at,'localtime')=date(?)`, date).Scan(&creditReceived)
	received := total - fiadoTotal + creditReceived
	jsonOut(w, 200, map[string]any{
		"date":                           date,
		"total_cents":                    total,
		"count":                          count,
		"ticket_cents":                   ticket,
		"by_method":                      byMethod,
		"top_product":                    top,
		"low_stock":                      lowOut,
		"fiado_cents":                    fiadoTotal,
		"credit_payments_received_cents": creditReceived,
		"received_cents":                 received,
	})
}

// ----------------------------------------------------------------- fiado ---

func (a *App) creditBalance(db interface {
	QueryRow(query string, args ...any) *sql.Row
}, customerID int64) (debt, paid int64, err error) {
	err = db.QueryRow(`SELECT
		COALESCE((SELECT SUM(amount_cents) FROM credit_accounts WHERE customer_id=?),0),
		COALESCE((SELECT SUM(amount_cents) FROM credit_payments WHERE customer_id=?),0)`,
		customerID, customerID).Scan(&debt, &paid)
	return debt, paid, err
}

// POST /api/credit {customer_id, sale_id?, amount_cents, note?} registra a
// dívida; GET /api/credit lista saldos por cliente (quem já teve fiado).
func (a *App) credit(w http.ResponseWriter, r *http.Request) {
	if !a.ensureRodada3(w) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		rows, err := a.db.Query(`SELECT c.id,c.name,
			COALESCE((SELECT SUM(amount_cents) FROM credit_accounts WHERE customer_id=c.id),0),
			COALESCE((SELECT SUM(amount_cents) FROM credit_payments WHERE customer_id=c.id),0),
			COALESCE((SELECT MIN(due_date) FROM credit_accounts WHERE customer_id=c.id AND due_date IS NOT NULL AND due_date<>''),'')
			FROM customers c
			WHERE EXISTS(SELECT 1 FROM credit_accounts WHERE customer_id=c.id)
			   OR EXISTS(SELECT 1 FROM credit_payments WHERE customer_id=c.id)
			ORDER BY c.name COLLATE NOCASE`)
		if err != nil {
			http.Error(w, "Não foi possível consultar o fiado", 500)
			return
		}
		defer rows.Close()
		type balance struct {
			CustomerID   int64  `json:"customer_id"`
			CustomerName string `json:"customer_name"`
			Debt         int64  `json:"total_debt_cents"`
			Paid         int64  `json:"total_paid_cents"`
			Balance      int64  `json:"balance_cents"`
			NextDueDate  string `json:"next_due_date"`
			Overdue      bool   `json:"overdue"`
		}
		out := []balance{}
		for rows.Next() {
			var b balance
			if err := rows.Scan(&b.CustomerID, &b.CustomerName, &b.Debt, &b.Paid, &b.NextDueDate); err != nil {
				http.Error(w, "Erro ao ler saldos de fiado", 500)
				return
			}
			b.Balance = b.Debt - b.Paid
			b.Overdue = b.Balance > 0 && b.NextDueDate != "" && b.NextDueDate < time.Now().Format("2006-01-02")
			out = append(out, b)
		}
		if err := rows.Err(); err != nil {
			http.Error(w, "Erro ao ler saldos de fiado", 500)
			return
		}
		jsonOut(w, 200, out)
	case http.MethodPost:
		var req struct {
			CustomerID int64  `json:"customer_id"`
			SaleID     int64  `json:"sale_id"`
			Amount     int64  `json:"amount_cents"`
			Note       string `json:"note"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		req.Note = strings.TrimSpace(req.Note)
		if req.CustomerID <= 0 || req.Amount <= 0 || req.Amount > 1000000000000 || req.SaleID < 0 || len(req.Note) > 500 {
			http.Error(w, "Informe cliente, valor válido e observação de até 500 caracteres", 400)
			return
		}
		var customerName string
		if err := a.db.QueryRow("SELECT name FROM customers WHERE id=?", req.CustomerID).Scan(&customerName); err != nil {
			http.Error(w, "Cliente não encontrado", 404)
			return
		}
		if req.SaleID > 0 {
			var saleCustomer sql.NullInt64
			if err := a.db.QueryRow("SELECT customer_id FROM sales WHERE id=?", req.SaleID).Scan(&saleCustomer); err != nil {
				http.Error(w, "Venda não encontrada", 404)
				return
			}
			if saleCustomer.Valid && saleCustomer.Int64 != req.CustomerID {
				http.Error(w, "A venda pertence a outro cliente", 400)
				return
			}
		}
		userID := requestUserID(a, r)
		if req.SaleID > 0 {
			var existingID, existingAmount int64
			err := a.db.QueryRow("SELECT id,amount_cents FROM credit_accounts WHERE sale_id=? ORDER BY id LIMIT 1", req.SaleID).Scan(&existingID, &existingAmount)
			if err == nil {
				debt, paid, berr := a.creditBalance(a.db, req.CustomerID)
				if berr != nil {
					http.Error(w, "Não foi possível ler o saldo do fiado", 500)
					return
				}
				jsonOut(w, 200, map[string]any{
					"id": existingID, "customer_id": req.CustomerID, "customer_name": customerName,
					"sale_id": req.SaleID, "amount_cents": existingAmount, "balance_cents": debt - paid,
				})
				return
			}
		}
		res, err := a.db.Exec(`INSERT INTO credit_accounts(customer_id,sale_id,amount_cents,note,created_by) VALUES(?,NULLIF(?,0),?,?,?)`,
			req.CustomerID, req.SaleID, req.Amount, req.Note, nullableUserID(userID))
		if err != nil {
			http.Error(w, "Não foi possível registrar o fiado", 500)
			return
		}
		id, err := res.LastInsertId()
		if err != nil {
			http.Error(w, "Não foi possível identificar o fiado", 500)
			return
		}
		debt, paid, err := a.creditBalance(a.db, req.CustomerID)
		if err != nil {
			http.Error(w, "Fiado registrado, mas não foi possível ler o saldo", 500)
			return
		}
		a.writeAudit(userID, "credit_created", "customer", strconv.FormatInt(req.CustomerID, 10),
			fmt.Sprintf("Fiado de %d centavos para %s", req.Amount, customerName))
		jsonOut(w, 201, map[string]any{
			"id": id, "customer_id": req.CustomerID, "customer_name": customerName,
			"sale_id": req.SaleID, "amount_cents": req.Amount, "balance_cents": debt - paid,
		})
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Método não permitido", 405)
	}
}

// POST /api/credit/payments {customer_id, amount_cents, method,
// idempotency_key?} — parcial ou total, sem passar do saldo. Pagamento em
// dinheiro com caixa aberto neste terminal entra na gaveta (cash_session_id)
// e no esperado do fechamento; sem caixa aberto é aceito e fica fora da
// gaveta (cash_session_id nulo). Idempotente: mesma chave (campo ou header
// Idempotency-Key) devolve o pagamento original sem registrar outro; sem
// chave, envio idêntico imediato do mesmo operador/terminal também é
// reconhecido como repetição (ver idempotency.go).
func (a *App) creditPayments(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Método não permitido", 405)
		return
	}
	if !a.ensureRodada3(w) {
		return
	}
	var req struct {
		CustomerID     int64  `json:"customer_id"`
		Amount         int64  `json:"amount_cents"`
		Method         string `json:"method"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Method = strings.TrimSpace(req.Method)
	methods := map[string]bool{"cash": true, "pix": true, "debit": true, "credit": true, "voucher": true}
	if req.CustomerID <= 0 || req.Amount <= 0 || req.Amount > 1000000000000 || !methods[req.Method] {
		http.Error(w, "Informe cliente, valor válido e forma de pagamento", 400)
		return
	}
	clientIdempotencyKey, keyOK := idempotencyKeyFromRequest(r, req.IdempotencyKey)
	if !keyOK {
		http.Error(w, "Chave de idempotência inválida: use 8 a 128 caracteres [A-Za-z0-9._:-], igual no header e no corpo", 400)
		return
	}
	var sessionID any
	terminalIDForSession, _, _ := resolveCashTerminal(a.db, terminalKey(r))
	// Resolver o operador ANTES de abrir a transação: o banco roda com
	// MaxOpenConns(1), então consultar a.db (currentUser) com a transação
	// aberta esperando a única conexão trava para sempre (deadlock).
	userID := requestUserID(a, r)
	tx, err := a.db.Begin()
	if err != nil {
		http.Error(w, "Não foi possível registrar o pagamento", 500)
		return
	}
	defer tx.Rollback()
	// Idempotência antes do saldo: retry do pagamento que zerou o fiado
	// devolve o pagamento original, não "sem saldo em aberto".
	idemHash := idempotencyHash(map[string]any{
		"customer_id": req.CustomerID, "amount_cents": req.Amount, "method": req.Method,
	})
	idem := resolveIdempotency(clientIdempotencyKey, "credit_payment", idemHash, userID, terminalKey(r))
	stored, replay, idemErr := lookupIdempotency(tx, "credit_payment", idem)
	if errors.Is(idemErr, errIdempotencyConflict) {
		http.Error(w, "Esta chave de idempotência já foi usada com outros dados de pagamento", 409)
		return
	}
	if idemErr != nil {
		http.Error(w, "Não foi possível verificar a idempotência do pagamento", 500)
		return
	}
	if replay {
		_ = tx.Rollback()
		a.writeAudit(userID, "credit_payment_duplicate_replayed", "customer", strconv.FormatInt(req.CustomerID, 10), "Envio duplicado do mesmo pagamento de fiado reconhecido; nada gravado de novo")
		replayIdempotency(w, stored)
		return
	}
	// Sessão resolvida DENTRO da transação: se o caixa fechou no meio,
	// o recebimento não entra em caixa fechado.
	if terminalIDForSession > 0 {
		var sid int64
		if err := tx.QueryRow(`SELECT id FROM cash_sessions WHERE status='open' AND terminal_id=? ORDER BY id DESC LIMIT 1`, terminalIDForSession).Scan(&sid); err == nil {
			sessionID = sid
		}
	}
	var customerName string
	if err := tx.QueryRow("SELECT name FROM customers WHERE id=?", req.CustomerID).Scan(&customerName); err != nil {
		http.Error(w, "Cliente não encontrado", 404)
		return
	}
	debt, paid, err := a.creditBalance(tx, req.CustomerID)
	if err != nil {
		http.Error(w, "Não foi possível consultar o saldo", 500)
		return
	}
	balance := debt - paid
	if balance <= 0 {
		http.Error(w, "Cliente sem saldo de fiado em aberto", 409)
		return
	}
	if req.Amount > balance {
		http.Error(w, fmt.Sprintf("Pagamento maior que o saldo do fiado (%d centavos)", balance), 409)
		return
	}
	res, err := tx.Exec(`INSERT INTO credit_payments(customer_id,amount_cents,method,cash_session_id,operator_id) VALUES(?,?,?,?,?)`,
		req.CustomerID, req.Amount, req.Method, sessionID, nullableUserID(userID))
	if err != nil {
		http.Error(w, "Não foi possível registrar o pagamento", 500)
		return
	}
	id, err := res.LastInsertId()
	if err != nil {
		http.Error(w, "Não foi possível identificar o pagamento", 500)
		return
	}
	responseBody, err := json.Marshal(map[string]any{
		"id": id, "customer_id": req.CustomerID, "customer_name": customerName,
		"amount_cents": req.Amount, "method": req.Method,
		"balance_cents": balance - req.Amount, "cash_session_id": sessionID,
	})
	if err != nil {
		http.Error(w, "Não foi possível registrar o pagamento", 500)
		return
	}
	// A chave grava na mesma transação do pagamento.
	if err := storeIdempotency(tx, "credit_payment", idem, userID, 201, responseBody, id); err != nil {
		_ = tx.Rollback()
		if isIdempotencyUniqueViolation(err) && a.replayAfterUniqueViolation(w, "credit_payment", idem) {
			return
		}
		http.Error(w, "Não foi possível registrar o pagamento", 500)
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "Não foi possível confirmar o pagamento", 500)
		return
	}
	a.writeAudit(userID, "credit_payment", "customer", strconv.FormatInt(req.CustomerID, 10),
		fmt.Sprintf("Pagamento de fiado de %d centavos (%s) de %s", req.Amount, req.Method, customerName))
	writeJSONBody(w, 201, responseBody)
}

// ------------------------------------------------- master via suporte ---

// supportCodePublicKey é a pública embutida; variável só para os testes
// assinarem códigos com um par descartável.
var supportCodePublicKey = func() ed25519.PublicKey { return licenca.PublicaEmbutida() }

// createOrPromoteMaster é o ÚNICO caminho para criar/promover administrador
// master (global_admin) numa instalação nova: código de suporte assinado
// pela chave privada do vendedor, amarrado a esta máquina, válido por até
// 24h e de uso único. Não existe senha universal/default.
func (a *App) createOrPromoteMaster(code, username, displayName, password string) (*authUser, int, error) {
	if _, err := licenca.ValidarCodigoSuporte(supportCodePublicKey(), code, a.machineCode(), time.Now()); err != nil {
		return nil, http.StatusForbidden, err
	}
	username = strings.TrimSpace(username)
	if username == "" {
		username = "master"
	}
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		displayName = "Administrador Master"
	}
	if len(username) < 3 || len(username) > 64 || len(displayName) > 120 {
		return nil, 400, errors.New("Informe usuário (3 a 64 caracteres) e nome válidos")
	}
	hash, err := passwordHash(password)
	if err != nil {
		return nil, 400, err
	}
	if err := ensureRodada3Tables(a.db); err != nil {
		return nil, 500, errors.New("Não foi possível preparar o acesso master")
	}
	_, _ = ensureLicenseState(a.licenseDB(), time.Now())
	// Uso único de verdade: o marcador hasheia a forma CANÔNICA do código
	// (sem hífens, espaços nem quebras — a validação ignora tudo isso, então
	// o marcador também precisa ignorar, senão tirar os hífens reusa).
	// Também confere o marcador antigo (com hífens) de versões anteriores.
	canonical := strings.NewReplacer("-", "", " ", "", "\n", "", "\r", "", "\t", "").Replace(strings.ToUpper(strings.TrimSpace(code)))
	sum := sha256.Sum256([]byte(canonical))
	usedKey := "support_code_used_" + hex.EncodeToString(sum[:])
	legacyNormalized := strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(code)), " ", "")
	legacySum := sha256.Sum256([]byte(legacyNormalized))
	legacyUsedKey := "support_code_used_" + hex.EncodeToString(legacySum[:])
	// Reivindica o código e cria/promove o master na MESMA transação:
	// erro ao gravar o uso não é ignorado e duas requisições simultâneas
	// não passam as duas.
	tx, err := a.db.Begin()
	if err != nil {
		return nil, 500, errors.New("Não foi possível preparar o acesso master")
	}
	defer tx.Rollback()
	var existing string
	if err := tx.QueryRow("SELECT value FROM settings WHERE key IN (?,?) LIMIT 1", usedKey, legacyUsedKey).Scan(&existing); err == nil {
		return nil, http.StatusConflict, errors.New("Este código de suporte já foi usado. Peça um novo ao suporte MarKys.")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, 500, errors.New("Não foi possível preparar o acesso master")
	}
	res, err := tx.Exec(`INSERT INTO settings(key,value,updated_at) VALUES(?,?,CURRENT_TIMESTAMP) ON CONFLICT(key) DO NOTHING`,
		usedKey, time.Now().Format(time.RFC3339))
	if err != nil {
		return nil, 500, errors.New("Não foi possível registrar o uso do código de suporte")
	}
	if claimed, _ := res.RowsAffected(); claimed == 0 {
		return nil, http.StatusConflict, errors.New("Este código de suporte já foi usado. Peça um novo ao suporte MarKys.")
	}
	var id int64
	err = tx.QueryRow("SELECT id FROM users WHERE username=? COLLATE NOCASE", username).Scan(&id)
	if err == nil {
		if _, err = tx.Exec("UPDATE users SET password_hash=?,display_name=?,role='admin',active=1 WHERE id=?", hash, displayName, id); err != nil {
			return nil, 500, errors.New("Não foi possível promover o administrador master")
		}
	} else if errors.Is(err, sql.ErrNoRows) {
		res, err := tx.Exec("INSERT INTO users(username,password_hash,display_name,role,active) VALUES(?,?,?,'admin',1)", username, hash, displayName)
		if err != nil {
			return nil, 500, errors.New("Não foi possível criar o administrador master")
		}
		if id, err = res.LastInsertId(); err != nil {
			return nil, 500, errors.New("Não foi possível confirmar o administrador master")
		}
	} else {
		return nil, 500, errors.New("Não foi possível localizar o usuário")
	}
	if err := tx.Commit(); err != nil {
		return nil, 500, errors.New("Não foi possível confirmar o administrador master")
	}
	a.writeAudit(id, "master_created_via_support_code", "user", strconv.FormatInt(id, 10),
		"Administrador master criado/promovido com código de suporte assinado")
	return &authUser{ID: id, Username: username, DisplayName: displayName, Role: "admin", Active: true, CompanyID: 0, GlobalAdmin: true}, 200, nil
}

// POST /api/auth/support-master {code, name, password, username?}
// Cria/promove o master e já abre a sessão dele. Acessível sem login e com
// teste vencido/máquina bloqueada (é o caminho de suporte); a credencial é
// o próprio código assinado.
func (a *App) authSupportMaster(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Método não permitido", 405)
		return
	}
	var req struct {
		Code     string `json:"code"`
		Name     string `json:"name"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		http.Error(w, "Informe o código de suporte gerado pelo suporte MarKys.", 400)
		return
	}
	user, status, err := a.createOrPromoteMaster(req.Code, req.Username, req.Name, req.Password)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	a.createSession(w, user.ID, 0)
	jsonOut(w, 200, map[string]any{"ok": true, "user": user})
}
