package main

import (
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

func TestMachineRegistration(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	// Primeira execução registra sem bloquear.
	ok, err := checkMachineRegistration(db, "maquina-a")
	if err != nil || !ok {
		t.Fatalf("primeira execução deveria registrar e liberar: ok=%v err=%v", ok, err)
	}
	// Mesma máquina continua liberada.
	ok, err = checkMachineRegistration(db, "maquina-a")
	if err != nil || !ok {
		t.Fatalf("mesma máquina deveria continuar liberada: ok=%v err=%v", ok, err)
	}
	// Cópia em outra máquina é bloqueada.
	ok, err = checkMachineRegistration(db, "maquina-b")
	if err != nil || ok {
		t.Fatalf("outra máquina deveria ser bloqueada: ok=%v err=%v", ok, err)
	}
	// Liberação do master troca o registro.
	if _, err := db.Exec(`UPDATE machine_registration SET fingerprint='maquina-b' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	ok, err = checkMachineRegistration(db, "maquina-b")
	if err != nil || !ok {
		t.Fatalf("máquina liberada deveria funcionar: ok=%v err=%v", ok, err)
	}
	if machineFingerprint() == "" {
		t.Fatal("impressão digital da máquina não pode ser vazia")
	}
}
