package main

import (
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"example.com/markys-pdv/internal/licenca"
)

// Licença de uso (compra única, ativação offline):
//   - Instalação nova: 7 dias de teste grátis a partir da primeira execução.
//   - Teste vencido sem ativação: APIs de negócio bloqueiam; status, ativação
//     e login continuam acessíveis.
//   - Chave válida (assinada, amarrada ao código desta máquina): libera pra sempre.
//   - Instalação legada (já tinha usuário/empresa antes desta versão, ex.: a do
//     próprio dan): considerada ativada, para nunca travar quem já usava o
//     sistema antes de existir licença.
//   - Âncora fora do banco (license_anchor.go): restaurar backup antigo ou
//     apagar o banco não reinicia/rejuvenesce o teste.

const trialDays = 7

type licenseState struct {
	TrialStartedAt time.Time
	LastSeenAt     time.Time // maior data já vista; voltar o relógio não estende o teste
	ActivatedKey   string
	CustomerName   string
	ActivatedAt    string
	Legacy         bool
	AnchorTampered bool // âncora adulterada/ilegível: teste falha fechado
	KeyValid       bool // chave gravada revalidada (assinatura + esta máquina)
	LegacyTrusted  bool // legado confirmado pela âncora/primeira detecção
}

// licensePublicKey é a pública embutida; variável só para os testes
// assinarem chaves com um par descartável.
var licensePublicKey = func() ed25519.PublicKey { return licenca.PublicaEmbutida() }

func ensureLicenseTable(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS license_state(
		id INTEGER PRIMARY KEY CHECK(id=1),
		trial_started_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
		activated_key TEXT NOT NULL DEFAULT '',
		customer_name TEXT NOT NULL DEFAULT '',
		activated_at TEXT NOT NULL DEFAULT '',
		legacy INTEGER NOT NULL DEFAULT 0,
		last_seen_at TEXT NOT NULL DEFAULT '')`)
	if err != nil {
		return err
	}
	// Bancos já existentes podem ter a license_state antiga do schema.sql
	// (license_key_id/license_payload/...), criada antes da ativação: o
	// CREATE IF NOT EXISTS acima não altera tabela existente, então as
	// colunas novas precisam entrar por ALTER. Erro de coluna duplicada é
	// esperado nas execuções seguintes.
	for _, column := range []string{
		`trial_started_at TEXT NOT NULL DEFAULT ''`,
		`activated_key TEXT NOT NULL DEFAULT ''`,
		`customer_name TEXT NOT NULL DEFAULT ''`,
		`activated_at TEXT NOT NULL DEFAULT ''`,
		`legacy INTEGER NOT NULL DEFAULT 0`,
		`last_seen_at TEXT NOT NULL DEFAULT ''`,
	} {
		_, _ = db.Exec(`ALTER TABLE license_state ADD COLUMN ` + column)
	}
	return nil
}

// hasExistingData reports whether this database already had users or companies
// before the license feature existed (legacy install that must not be locked).
func hasExistingData(db *sql.DB) bool {
	var users int
	if err := db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&users); err == nil && users > 0 {
		return true
	}
	var companies int
	if err := db.QueryRow(`SELECT COUNT(*) FROM companies`).Scan(&companies); err == nil && companies > 0 {
		return true
	}
	return false
}

// ensureLicenseState creates the license row on first run: legacy installs are
// marked activated; fresh installs start the 7-day trial now. It then merges
// the database state with the out-of-database anchor (license_anchor.go):
// oldest trial start and newest last-seen win, so restoring an old backup
// or deleting the database never rejuvenates/restarts the trial.
func ensureLicenseState(db *sql.DB, now time.Time) (licenseState, error) {
	var st licenseState
	if err := ensureLicenseTable(db); err != nil {
		return st, err
	}
	anchor, anchorExists, anchorTampered := loadLicenseAnchor()
	newLegacy := false
	var trialStarted, activatedKey, customerName, activatedAt, lastSeen string
	var legacy int
	err := db.QueryRow(`SELECT trial_started_at,activated_key,customer_name,activated_at,legacy,last_seen_at FROM license_state WHERE id=1`).
		Scan(&trialStarted, &activatedKey, &customerName, &activatedAt, &legacy, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		legacy = 0
		// Legada só sem âncora: se a âncora existe, esta máquina já rodou
		// esta versão — banco restaurado com usuários não vira "legada".
		if !anchorExists && hasExistingData(db) {
			legacy = 1
			newLegacy = true
		}
		started := now.UTC().Format("2006-01-02 15:04:05")
		if _, err := db.Exec(`INSERT INTO license_state(id,trial_started_at,legacy,last_seen_at) VALUES(1,?,?,?)`, started, legacy, started); err != nil {
			return st, err
		}
		st.TrialStartedAt = now
		st.LastSeenAt = now
		st.Legacy = legacy == 1
	} else if err != nil {
		return st, err
	} else {
		st.TrialStartedAt, _ = time.Parse("2006-01-02 15:04:05", trialStarted)
		if st.TrialStartedAt.IsZero() {
			// Linha herdada da tabela antiga (sem início de teste):
			// o teste começa agora, não vencido desde o ano 1. Se houver
			// âncora, a combinação abaixo ainda puxa para a data dela.
			st.TrialStartedAt = now
		}
		st.LastSeenAt, _ = time.Parse("2006-01-02 15:04:05", lastSeen)
		st.ActivatedKey = activatedKey
		st.CustomerName = customerName
		st.ActivatedAt = activatedAt
		st.Legacy = legacy == 1
	}
	// Combinação banco × âncora.
	if anchorExists && !anchorTampered {
		if anchorStart := parseAnchorTime(anchor.TrialStartedAt); !anchorStart.IsZero() &&
			(st.TrialStartedAt.IsZero() || anchorStart.Before(st.TrialStartedAt)) {
			st.TrialStartedAt = anchorStart
		}
		if anchorSeen := parseAnchorTime(anchor.LastSeenAt); anchorSeen.After(st.LastSeenAt) {
			st.LastSeenAt = anchorSeen
		}
	}
	// Ativação REVALIDADA a cada consulta: chave gravada só vale com
	// assinatura íntegra para ESTA máquina — editar o SQLite com uma chave
	// inventada ou de outro PC não ativa. Legado só vale confirmado: ou
	// detectado agora (dados pré-licença, sem âncora), ou com a âncora
	// (assinada e amarrada à máquina) registrando a ativação. legacy=1
	// editado num banco em teste não tem âncora ativada e não vale.
	if st.ActivatedKey != "" {
		_, err := licenca.ValidarChave(licensePublicKey(), st.ActivatedKey, licenca.CodigoMaquina(machineFingerprint()))
		st.KeyValid = err == nil
	}
	anchorActivated := anchorExists && !anchorTampered && anchor.Activated
	st.LegacyTrusted = newLegacy || anchorActivated
	if !st.LegacyTrusted {
		st.Legacy = false
	}
	st.AnchorTampered = anchorTampered
	// Relógio monotônico: guarda a maior data já vista. Se o relógio do
	// Windows voltar pra trás, o "agora" efetivo continua sendo last_seen_at
	// e o teste não ganha dia nenhum.
	if now.After(st.LastSeenAt) {
		st.LastSeenAt = now
	}
	// Grava o estado combinado de volta nos dois lugares. Âncora adulterada
	// de instalação NÃO ativada não é sobrescrita (senão adulterar + abrir
	// o sistema "consertaria" a âncora com datas do banco restaurado).
	_, _ = db.Exec(`UPDATE license_state SET trial_started_at=?, last_seen_at=? WHERE id=1`,
		st.TrialStartedAt.UTC().Format("2006-01-02 15:04:05"),
		st.LastSeenAt.UTC().Format("2006-01-02 15:04:05"))
	if !anchorTampered || st.activated() {
		saveLicenseAnchor(st)
	}
	return st, nil
}

func (st licenseState) activated() bool { return st.KeyValid || st.LegacyTrusted }

// statusAt: "ativada" | "teste" | "vencida", plus whole trial days remaining.
func (st licenseState) statusAt(now time.Time) (string, int) {
	if st.activated() {
		return "ativada", 0
	}
	if st.AnchorTampered {
		// Âncora adulterada/ilegível: falha fechado no teste. Ativação por
		// chave continua liberando (ramo acima, nunca bloqueado por isto).
		return "vencida", 0
	}
	// Agora efetivo: nunca antes da maior data já vista (anti-burla de relógio).
	if st.LastSeenAt.After(now) {
		now = st.LastSeenAt
	}
	deadline := st.TrialStartedAt.AddDate(0, 0, trialDays)
	if !now.Before(deadline) {
		return "vencida", 0
	}
	remaining := int(deadline.Sub(now).Hours() / 24)
	if deadline.Sub(now)%(24*time.Hour) > 0 {
		remaining++
	}
	return "teste", remaining
}

func (a *App) licenseDB() *sql.DB {
	if a.masterDB != nil {
		return a.masterDB
	}
	return a.db
}

func (a *App) machineCode() string {
	return licenca.CodigoMaquina(machineFingerprint())
}

// licenseBlocked reports whether business APIs must refuse work because the
// trial expired without activation. On any storage error it fails open so a
// database hiccup never locks a paying customer out.
func (a *App) licenseBlocked() bool {
	db := a.licenseDB()
	if db == nil {
		return false
	}
	st, err := ensureLicenseState(db, time.Now())
	if err != nil {
		return false
	}
	status, _ := st.statusAt(time.Now())
	return status == "vencida"
}

func (a *App) licenseStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "Método não permitido", http.StatusMethodNotAllowed)
		return
	}
	st, err := ensureLicenseState(a.licenseDB(), time.Now())
	if err != nil {
		http.Error(w, "Não foi possível consultar a licença", http.StatusInternalServerError)
		return
	}
	status, remaining := st.statusAt(time.Now())
	jsonOut(w, http.StatusOK, map[string]any{
		"status":         status, // ativada | teste | vencida
		"machine_code":   a.machineCode(),
		"trial_days":     trialDays,
		"days_remaining": remaining,
		"customer_name":  st.CustomerName,
		"legacy":         st.Legacy,
	})
}

func (a *App) licenseActivate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Método não permitido", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil || strings.TrimSpace(body.Key) == "" {
		http.Error(w, "Cole a chave de ativação para continuar.", http.StatusBadRequest)
		return
	}
	payload, err := licenca.ValidarChave(licensePublicKey(), body.Key, a.machineCode())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	db := a.licenseDB()
	if _, err := ensureLicenseState(db, time.Now()); err != nil {
		http.Error(w, "Não foi possível preparar a ativação", http.StatusInternalServerError)
		return
	}
	if _, err := db.Exec(`UPDATE license_state SET activated_key=?, customer_name=?, activated_at=CURRENT_TIMESTAMP WHERE id=1`,
		strings.TrimSpace(body.Key), payload.Cliente); err != nil {
		http.Error(w, "Não foi possível salvar a ativação", http.StatusInternalServerError)
		return
	}
	// Registra a ativação também na âncora fora do banco.
	_, _ = ensureLicenseState(db, time.Now())
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":            true,
		"status":        "ativada",
		"customer_name": payload.Cliente,
		"message":       "Sistema ativado. Obrigado pela compra!",
	})
}
