package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strings"
)

// machineFingerprint identifies the computer running the server. It mixes the
// host name, operating system and the hardware (MAC) addresses of its network
// interfaces, so copying the program/database to another computer changes it.
func machineFingerprint() string {
	host, _ := os.Hostname()
	parts := []string{strings.ToLower(strings.TrimSpace(host)), runtime.GOOS, runtime.GOARCH}
	if ifaces, err := net.Interfaces(); err == nil {
		macs := []string{}
		for _, iface := range ifaces {
			if iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			mac := iface.HardwareAddr.String()
			if mac != "" && mac != "00:00:00:00:00:00" {
				macs = append(macs, mac)
			}
		}
		sort.Strings(macs)
		parts = append(parts, macs...)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}

func ensureMachineTable(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS machine_registration(
		id INTEGER PRIMARY KEY CHECK(id=1),
		fingerprint TEXT NOT NULL,
		registered_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)`)
	return err
}

// checkMachineRegistration registers the machine on first run (never blocking a
// fresh install) and reports whether the stored registration belongs to this
// computer. A mismatch means the installation was copied to another machine.
func checkMachineRegistration(db *sql.DB, fingerprint string) (bool, error) {
	if err := ensureMachineTable(db); err != nil {
		return false, err
	}
	var stored string
	err := db.QueryRow(`SELECT fingerprint FROM machine_registration WHERE id=1`).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := db.Exec(`INSERT INTO machine_registration(id,fingerprint) VALUES(1,?)`, fingerprint); err != nil {
			return false, err
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return stored == fingerprint, nil
}

func (a *App) machineBlocked() bool {
	db := a.masterDB
	if db == nil {
		db = a.db
	}
	if db == nil {
		return false
	}
	ok, err := checkMachineRegistration(db, machineFingerprint())
	return err == nil && !ok
}

// machineRelease lets the master administrator (global admin) authorize this
// computer, e.g. after a legitimate hardware change or reinstallation.
func (a *App) machineRelease(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Método não permitido", http.StatusMethodNotAllowed)
		return
	}
	u := a.currentUser(r)
	if u == nil || !u.GlobalAdmin {
		http.Error(w, "Somente o administrador master pode liberar esta máquina", http.StatusForbidden)
		return
	}
	db := a.masterDB
	if db == nil {
		db = a.db
	}
	if err := ensureMachineTable(db); err != nil {
		http.Error(w, "Não foi possível registrar a máquina", http.StatusInternalServerError)
		return
	}
	if _, err := db.Exec(`INSERT INTO machine_registration(id,fingerprint) VALUES(1,?)
		ON CONFLICT(id) DO UPDATE SET fingerprint=excluded.fingerprint, updated_at=CURRENT_TIMESTAMP`,
		machineFingerprint()); err != nil {
		http.Error(w, "Não foi possível liberar esta máquina", http.StatusInternalServerError)
		return
	}
	a.writeAudit(u.ID, "machine_released", "machine", "", "Máquina liberada pelo administrador master")
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "message": "Máquina liberada para esta instalação."})
}
