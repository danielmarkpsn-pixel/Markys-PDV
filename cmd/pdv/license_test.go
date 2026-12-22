package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"example.com/markys-pdv/internal/licenca"
	_ "modernc.org/sqlite"
)

// signedTestKey instala um par descartável como pública da licença e devolve
// uma chave de ativação válida para esta máquina.
func signedTestKey(t *testing.T) string {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	original := licensePublicKey
	licensePublicKey = func() ed25519.PublicKey { return pub }
	t.Cleanup(func() { licensePublicKey = original })
	key, err := licenca.GerarChave(priv, licenca.Payload{
		CodigoMaquina: licenca.CodigoMaquina(machineFingerprint()), Cliente: "Cliente"})
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// openLicenseTestDB points the license anchor at a fresh temp file (never the
// real user config dir) and returns an empty in-memory database.
func openLicenseTestDB(t *testing.T) *sql.DB {
	t.Helper()
	previous := licenseAnchorPathOverride
	licenseAnchorPathOverride = filepath.Join(t.TempDir(), "licenca-ancora.json")
	t.Cleanup(func() { licenseAnchorPathOverride = previous })
	return openRawLicenseTestDB(t)
}

// openRawLicenseTestDB creates another database WITHOUT touching the anchor
// path — simulates restoring a backup / deleting the database on the same
// machine (same anchor).
func openRawLicenseTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE users(id INTEGER PRIMARY KEY, username TEXT);
		CREATE TABLE companies(id INTEGER PRIMARY KEY, legal_name TEXT)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestLicenseTrialExpiresAndActivationFrees(t *testing.T) {
	db := openLicenseTestDB(t)
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	// Instalação nova: começa o teste de 7 dias.
	st, err := ensureLicenseState(db, start)
	if err != nil {
		t.Fatal(err)
	}
	if status, remaining := st.statusAt(start); status != "teste" || remaining != 7 {
		t.Fatalf("início deveria ser teste com 7 dias: %s/%d", status, remaining)
	}
	if status, _ := st.statusAt(start.AddDate(0, 0, 6)); status != "teste" {
		t.Fatalf("dia 6 ainda deveria ser teste: %s", status)
	}
	// Vencido sem ativação: bloqueia.
	if status, _ := st.statusAt(start.AddDate(0, 0, 7)); status != "vencida" {
		t.Fatalf("dia 7 deveria estar vencida: %s", status)
	}
	app := &App{db: db, masterDB: db}
	if _, err := db.Exec(`UPDATE license_state SET trial_started_at=? WHERE id=1`,
		time.Now().AddDate(0, 0, -8).UTC().Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}
	if !app.licenseBlocked() {
		t.Fatal("teste vencido deveria bloquear as APIs de negócio")
	}
	// Ativação libera pra sempre (chave assinada de verdade; a revalidação
	// recusa chave inventada — ver lote3).
	if _, err := db.Exec(`UPDATE license_state SET activated_key=?, customer_name='Cliente' WHERE id=1`, signedTestKey(t)); err != nil {
		t.Fatal(err)
	}
	if app.licenseBlocked() {
		t.Fatal("instalação ativada não deveria bloquear")
	}
	st, err = ensureLicenseState(db, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := st.statusAt(time.Now().AddDate(10, 0, 0)); status != "ativada" {
		t.Fatalf("ativada deveria valer pra sempre: %s", status)
	}
}

func TestLicenseLegacyInstallNotBlocked(t *testing.T) {
	db := openLicenseTestDB(t)
	// Instalação que já tinha usuário antes da licença (ex.: a do dan).
	if _, err := db.Exec(`INSERT INTO users(id,username) VALUES(1,'dan')`); err != nil {
		t.Fatal(err)
	}
	st, err := ensureLicenseState(db, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !st.Legacy {
		t.Fatal("instalação com dados existentes deveria ser legada/ativada")
	}
	if status, _ := st.statusAt(time.Now().AddDate(1, 0, 0)); status != "ativada" {
		t.Fatalf("legada nunca deveria vencer: %s", status)
	}
	app := &App{db: db, masterDB: db}
	if app.licenseBlocked() {
		t.Fatal("instalação legada não pode ser bloqueada")
	}
}

func TestLicenseClockRollbackDoesNotExtendTrial(t *testing.T) {
	db := openLicenseTestDB(t)
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	if _, err := ensureLicenseState(db, start); err != nil {
		t.Fatal(err)
	}
	// Seis dias depois o sistema é aberto: last_seen_at avança.
	st, err := ensureLicenseState(db, start.AddDate(0, 0, 6))
	if err != nil {
		t.Fatal(err)
	}
	if status, remaining := st.statusAt(start.AddDate(0, 0, 6)); status != "teste" || remaining != 1 {
		t.Fatalf("dia 6 deveria restar 1 dia: %s/%d", status, remaining)
	}
	// Burla: voltar o relógio do Windows pro início não devolve os dias.
	st, err = ensureLicenseState(db, start)
	if err != nil {
		t.Fatal(err)
	}
	if status, remaining := st.statusAt(start); status != "teste" || remaining != 1 {
		t.Fatalf("relógio voltado não deveria estender o teste: %s/%d", status, remaining)
	}
	// Vencido continua vencido mesmo com o relógio voltado.
	if _, err := ensureLicenseState(db, start.AddDate(0, 0, 8)); err != nil {
		t.Fatal(err)
	}
	st, err = ensureLicenseState(db, start)
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := st.statusAt(start); status != "vencida" {
		t.Fatalf("vencido com relógio voltado deveria continuar vencida: %s", status)
	}
}

func TestLicenseAnchorRestoreOldBackupDoesNotExtendTrial(t *testing.T) {
	db := openLicenseTestDB(t)
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if _, err := ensureLicenseState(db, start); err != nil {
		t.Fatal(err)
	}
	// Oito dias depois: teste vencido, âncora registra a data.
	if _, err := ensureLicenseState(db, start.AddDate(0, 0, 8)); err != nil {
		t.Fatal(err)
	}
	// Burla: restaurar backup do dia 1 (banco com início/last_seen antigos,
	// inclusive com usuário cadastrado) na mesma máquina/âncora.
	backup := openRawLicenseTestDB(t)
	if _, err := backup.Exec(`INSERT INTO users(id,username) VALUES(1,'cliente')`); err != nil {
		t.Fatal(err)
	}
	if err := ensureLicenseTable(backup); err != nil {
		t.Fatal(err)
	}
	day1 := start.UTC().Format("2006-01-02 15:04:05")
	if _, err := backup.Exec(`INSERT INTO license_state(id,trial_started_at,legacy,last_seen_at) VALUES(1,?,0,?)`, day1, day1); err != nil {
		t.Fatal(err)
	}
	st, err := ensureLicenseState(backup, start.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	if st.Legacy {
		t.Fatal("backup restaurado não deveria virar instalação legada")
	}
	if status, _ := st.statusAt(start.AddDate(0, 0, 1)); status != "vencida" {
		t.Fatalf("backup antigo não deveria rejuvenescer o teste: %s", status)
	}
}

func TestLicenseAnchorDeletingDatabaseKeepsExpiry(t *testing.T) {
	db := openLicenseTestDB(t)
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if _, err := ensureLicenseState(db, start); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureLicenseState(db, start.AddDate(0, 0, 8)); err != nil {
		t.Fatal(err)
	}
	// Apagar o banco e começar "do zero" na mesma máquina: a âncora mantém
	// o início original e o vencimento.
	fresh := openRawLicenseTestDB(t)
	st, err := ensureLicenseState(fresh, start.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	if !st.TrialStartedAt.Equal(start) {
		t.Fatalf("início do teste deveria vir da âncora: %v", st.TrialStartedAt)
	}
	if status, _ := st.statusAt(start.AddDate(0, 0, 1)); status != "vencida" {
		t.Fatalf("apagar o banco não deveria reiniciar o teste: %s", status)
	}
}

func TestLicenseAnchorTamperedFailsClosedButActivatedAndLegacyPass(t *testing.T) {
	db := openLicenseTestDB(t)
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if _, err := ensureLicenseState(db, start); err != nil {
		t.Fatal(err)
	}
	// Adulterar a âncora no meio do teste: falha fechado.
	if err := os.WriteFile(licenseAnchorPathOverride, []byte(`{"trial_started_at":"2999-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := ensureLicenseState(db, start.AddDate(0, 0, 2))
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := st.statusAt(start.AddDate(0, 0, 2)); status != "vencida" {
		t.Fatalf("âncora adulterada deveria falhar fechado: %s", status)
	}
	// Ativada por chave: âncora adulterada nunca bloqueia.
	if _, err := db.Exec(`UPDATE license_state SET activated_key=? WHERE id=1`, signedTestKey(t)); err != nil {
		t.Fatal(err)
	}
	st, err = ensureLicenseState(db, start.AddDate(0, 0, 2))
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := st.statusAt(start.AddDate(0, 0, 2)); status != "ativada" {
		t.Fatalf("ativada não pode ser bloqueada pela âncora: %s", status)
	}
	// legacy=1 editado + âncora adulterada NÃO ativa (lote 3): sem chave
	// válida nem âncora íntegra registrando ativação, falha fechado.
	if _, err := db.Exec(`UPDATE license_state SET activated_key='', legacy=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(licenseAnchorPathOverride, []byte("lixo"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err = ensureLicenseState(db, start.AddDate(0, 0, 2))
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := st.statusAt(start.AddDate(0, 0, 2)); status == "ativada" {
		t.Fatal("legacy editado com âncora adulterada não pode ativar")
	}
}
