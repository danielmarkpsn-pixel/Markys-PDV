package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// createCoreDB cria um banco MARKYS mínimo (tabelas centrais) com um produto
// marcador, já com checkpoint para o conteúdo estar no arquivo principal.
func createCoreDB(t *testing.T, path, marker string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	stmts := []string{
		`CREATE TABLE products(id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE users(id INTEGER PRIMARY KEY, username TEXT)`,
		`CREATE TABLE sales(id INTEGER PRIMARY KEY, total_cents INTEGER)`,
		`CREATE TABLE customers(id INTEGER PRIMARY KEY, name TEXT)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 300; i++ {
		if _, err := db.Exec(`INSERT INTO products(name) VALUES(?)`, fmt.Sprintf("%s-%d-%s", marker, i, strings.Repeat("A", 120))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
}

func corruptMiddlePages(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 16384 {
		t.Fatalf("banco de teste pequeno demais: %d bytes", len(raw))
	}
	for i := 8192; i < 8192*3 && i < len(raw); i++ {
		raw[i] = 0xFF
	}
	if err := os.WriteFile(path, raw, 0640); err != nil {
		t.Fatal(err)
	}
}

func TestInspectDatabaseStates(t *testing.T) {
	dir := t.TempDir()

	if corrupt, _, err := inspectDatabase(filepath.Join(dir, "nao-existe.db")); corrupt || err != nil {
		t.Fatalf("inexistente deveria ser instalação nova: corrupt=%v err=%v", corrupt, err)
	}
	empty := filepath.Join(dir, "vazio.db")
	if err := os.WriteFile(empty, nil, 0640); err != nil {
		t.Fatal(err)
	}
	if corrupt, _, err := inspectDatabase(empty); corrupt || err != nil {
		t.Fatalf("vazio deveria ser banco novo: corrupt=%v err=%v", corrupt, err)
	}

	valid := filepath.Join(dir, "valido.db")
	createCoreDB(t, valid, "ok")
	if corrupt, detail, err := inspectDatabase(valid); corrupt || err != nil {
		t.Fatalf("válido acusado: corrupt=%v detail=%q err=%v", corrupt, detail, err)
	}

	garbage := filepath.Join(dir, "lixo.db")
	if err := os.WriteFile(garbage, []byte(strings.Repeat("nao-e-sqlite!", 512)), 0640); err != nil {
		t.Fatal(err)
	}
	if corrupt, detail, err := inspectDatabase(garbage); !corrupt || err != nil || detail == "" {
		t.Fatalf("lixo deveria ser corrupção com detalhe: corrupt=%v detail=%q err=%v", corrupt, detail, err)
	}

	// Header válido, páginas de dados destruídas: o servidor antigo abria
	// normalmente por cima disso.
	malformed := filepath.Join(dir, "paginas.db")
	createCoreDB(t, malformed, "x")
	corruptMiddlePages(t, malformed)
	if corrupt, detail, err := inspectDatabase(malformed); !corrupt || err != nil {
		t.Fatalf("páginas corrompidas deveriam ser detectadas: corrupt=%v detail=%q err=%v", corrupt, detail, err)
	}
}

func TestHandleCorruptWithoutBackupPreservesAndExplains(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "markys-pdv.db")
	original := []byte(strings.Repeat("corrompido!", 512))
	if err := os.WriteFile(dbPath, original, 0640); err != nil {
		t.Fatal(err)
	}
	recovered, msg := handleCorruptDatabase(dbPath, "file is not a database", false, time.Now())
	if recovered {
		t.Fatal("sem backup não pode recuperar sozinho")
	}
	for _, want := range []string{corruptMessagePrefix, "NÃO foram apagados", supportWhatsApp, "Não foi encontrado backup"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("mensagem sem %q: %s", want, msg)
		}
	}
	after, err := os.ReadFile(dbPath)
	if err != nil || string(after) != string(original) {
		t.Fatalf("original foi alterado: err=%v igual=%v", err, string(after) == string(original))
	}
	preserved, err := filepath.Glob(dbPath + ".corrompido-*.db")
	if err != nil || len(preserved) != 1 {
		t.Fatalf("cópia datada esperada, achei %v (err=%v)", preserved, err)
	}
	copyRaw, err := os.ReadFile(preserved[0])
	if err != nil || string(copyRaw) != string(original) {
		t.Fatalf("cópia preservada difere do original: err=%v", err)
	}
}

func TestHandleCorruptWithBackupOffersThenRestoresOnlyOnRequest(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "markys-pdv.db")
	createCoreDB(t, dbPath, "atual")
	corruptMiddlePages(t, dbPath)
	// WAL velho ao lado: não pode ser aplicado sobre o banco restaurado.
	if err := os.WriteFile(dbPath+"-wal", []byte("wal-velho"), 0640); err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(dir, "backups")
	if err := os.MkdirAll(backupDir, 0750); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(backupDir, "markys-pdv-backup-20261220-180000.db")
	createCoreDB(t, backupPath, "backup-marcador")
	backupTime := time.Date(2026, 12, 20, 18, 0, 0, 0, time.Local)
	if err := os.Chtimes(backupPath, backupTime, backupTime); err != nil {
		t.Fatal(err)
	}
	// Backup mais novo, mas corrompido: deve ser pulado.
	newerBad := filepath.Join(backupDir, "markys-pdv-backup-20261221-180000.db")
	if err := os.WriteFile(newerBad, []byte(strings.Repeat("ruim!", 1024)), 0640); err != nil {
		t.Fatal(err)
	}
	newerTime := backupTime.Add(24 * time.Hour)
	if err := os.Chtimes(newerBad, newerTime, newerTime); err != nil {
		t.Fatal(err)
	}

	found, mod, ok := findLatestValidBackup(dir)
	if !ok || found != backupPath || !mod.Equal(backupTime) {
		t.Fatalf("backup válido mais recente errado: %q %v ok=%v", found, mod, ok)
	}

	// Sem pedido explícito: não restaura, só explica com a data do backup.
	before, _ := os.ReadFile(dbPath)
	recovered, msg := handleCorruptDatabase(dbPath, "malformed", false, time.Now())
	if recovered {
		t.Fatal("restaurau sem pedido explícito")
	}
	if !strings.Contains(msg, "20/12/2026") || !strings.Contains(msg, supportWhatsApp) {
		t.Fatalf("mensagem deveria citar data do backup e suporte: %s", msg)
	}
	after, _ := os.ReadFile(dbPath)
	if string(before) != string(after) {
		t.Fatal("banco corrompido foi alterado sem pedido de restauração")
	}

	// Com pedido: restaura, preserva corrompido e tira o WAL velho do caminho.
	recovered, msg = handleCorruptDatabase(dbPath, "malformed", true, time.Now())
	if !recovered {
		t.Fatalf("restauração pedida falhou: %s", msg)
	}
	if corrupt, detail, err := inspectDatabase(dbPath); corrupt || err != nil {
		t.Fatalf("banco restaurado não está íntegro: corrupt=%v detail=%q err=%v", corrupt, detail, err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var name string
	if err := db.QueryRow(`SELECT name FROM products ORDER BY id LIMIT 1`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(name, "backup-marcador-") {
		t.Fatalf("conteúdo restaurado não é o do backup: %q", name)
	}
	if _, err := os.Stat(dbPath + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("WAL velho continua no caminho ativo: err=%v", err)
	}
	if preserved, _ := filepath.Glob(dbPath + ".corrompido-*.db"); len(preserved) == 0 {
		t.Fatal("cópia datada do corrompido não existe após restauração")
	}
	if moved, _ := filepath.Glob(dbPath + ".corrompido-original-*"); len(moved) == 0 {
		t.Fatal("original corrompido não foi preservado renomeado")
	}
}

func TestListenAndFatalMessages(t *testing.T) {
	msg := listenMessage("0.0.0.0:2222", errors.New("listen tcp 0.0.0.0:2222: bind: address already in use"))
	for _, want := range []string{"porta 2222", "já está em uso", supportWhatsApp} {
		if !strings.Contains(msg, want) {
			t.Fatalf("mensagem de porta sem %q: %s", want, msg)
		}
	}
	winMsg := listenMessage("0.0.0.0:2222", errors.New("listen tcp 0.0.0.0:2222: bind: Only one usage of each socket address (protocol/network address/port) is normally permitted."))
	if !strings.Contains(winMsg, "já está em uso") {
		t.Fatalf("erro de porta do Windows não reconhecido: %s", winMsg)
	}

	output := "2026/12/22 log qualquer\n2026/12/22 " + fatalMarker + "A porta 2222 já está em uso.\n"
	if got := extractFatalMessage(output); got != "A porta 2222 já está em uso." {
		t.Fatalf("extractFatalMessage = %q", got)
	}
	if got := extractFatalMessage("sem marcador"); got != "" {
		t.Fatalf("sem marcador deveria ser vazio: %q", got)
	}
	if portFromAddr("0.0.0.0:2222", 1) != 2222 || portFromAddr("lixo", 2222) != 2222 {
		t.Fatal("portFromAddr errado")
	}
	if !isLockedError(errors.New("database is locked")) || isLockedError(errors.New("malformed")) {
		t.Fatal("isLockedError errado")
	}
}
