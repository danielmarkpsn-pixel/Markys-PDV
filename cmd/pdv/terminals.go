package main

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

func migrateCashTerminals(db *sql.DB) error {
	rows, err := db.Query("PRAGMA table_info(cash_sessions)")
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var def any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &def, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "terminal_id" {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if !found {
		if _, err := db.Exec("ALTER TABLE cash_sessions ADD COLUMN terminal_id INTEGER REFERENCES cash_terminals(id)"); err != nil {
			return err
		}
	}
	if _, err := db.Exec("CREATE INDEX IF NOT EXISTS idx_cash_sessions_terminal_status ON cash_sessions(terminal_id,status);"); err != nil {
		return err
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM cash_sessions").Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		if _, err := db.Exec("INSERT OR IGNORE INTO cash_terminals(id,device_key,name) VALUES(1,'legacy-terminal','Caixa 01')"); err != nil {
			return err
		}
		if _, err := db.Exec("UPDATE cash_sessions SET terminal_id=1 WHERE terminal_id IS NULL"); err != nil {
			return err
		}
		if _, err := db.Exec("UPDATE cash_sessions SET terminal_code='Caixa 01' WHERE terminal_id=1 AND (terminal_code='' OR terminal_code='PDV-01')"); err != nil {
			return err
		}
	}
	return nil
}

// resolveCashTerminal permanently binds one browser profile to one cash terminal.
func resolveCashTerminal(db *sql.DB, key string) (int64, string, error) {
	if db == nil {
		return 0, "", errors.New("Banco de dados indisponível")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		key = "legacy-terminal"
	}
	if key != "legacy-terminal" && (len(key) < 24 || len(key) > 128) {
		return 0, "", errors.New("Identificador deste terminal inválido. Atualize a página.")
	}
	var id int64
	var name string
	err := db.QueryRow("SELECT id,name FROM cash_terminals WHERE device_key=?", key).Scan(&id, &name)
	if err == nil {
		return id, name, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, "", err
	}

	// Preserve continuity: the first browser to access the upgraded system inherits
	// the legacy terminal (and any currently open legacy session).
	var registered, legacy int
	if err := db.QueryRow("SELECT COUNT(*) FROM cash_terminals WHERE device_key<>'legacy-terminal'").Scan(&registered); err != nil {
		return 0, "", err
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM cash_terminals WHERE id=1 AND device_key='legacy-terminal'").Scan(&legacy); err != nil {
		return 0, "", err
	}
	if legacy > 0 && registered == 0 {
		res, updateErr := db.Exec("UPDATE cash_terminals SET device_key=?,updated_at=CURRENT_TIMESTAMP WHERE id=1 AND device_key='legacy-terminal'", key)
		if updateErr != nil {
			return 0, "", updateErr
		}
		changed, _ := res.RowsAffected()
		if changed == 1 {
			if err := db.QueryRow("SELECT id,name FROM cash_terminals WHERE device_key=?", key).Scan(&id, &name); err != nil {
				return 0, "", err
			}
			return id, name, nil
		}
		// Another browser claimed the legacy terminal at the same time; this one gets a new ID.
	}
	res, err := db.Exec("INSERT INTO cash_terminals(device_key,name) VALUES(?,'')", key)
	if err != nil {
		if lookupErr := db.QueryRow("SELECT id,name FROM cash_terminals WHERE device_key=?", key).Scan(&id, &name); lookupErr == nil {
			return id, name, nil
		}
		return 0, "", err
	}
	id, err = res.LastInsertId()
	if err != nil {
		return 0, "", err
	}
	name = fmt.Sprintf("Caixa %02d", id)
	if _, err = db.Exec("UPDATE cash_terminals SET name=?,updated_at=CURRENT_TIMESTAMP WHERE id=?", name, id); err != nil {
		return 0, "", err
	}
	return id, name, nil
}

func terminalKey(r *http.Request) string { return r.Header.Get("X-PDV-Terminal") }

// cashReport is restricted by authMiddleware to administrators.
func (a *App) cashReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "Método não permitido", 405)
		return
	}
	if err := ensureRodada3Tables(a.db); err != nil {
		http.Error(w, "Não foi possível preparar o relatório de caixa", 500)
		return
	}
	terminalID := strings.TrimSpace(r.URL.Query().Get("terminal_id"))
	query := `SELECT t.id,t.name,c.id,c.opened_at,c.closed_at,c.status,COALESCE(c.opening_amount_cents,0),COALESCE(c.closing_amount_cents,0),
		COALESCE(SUM(CASE WHEN p.method='cash' THEN p.amount_cents ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN p.method='pix' THEN p.amount_cents ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN p.method='debit' THEN p.amount_cents ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN p.method='credit' THEN p.amount_cents ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN p.method='voucher' THEN p.amount_cents ELSE 0 END),0),
		COALESCE((SELECT SUM(amount_cents) FROM cash_movements WHERE cash_session_id=c.id AND type='sangria'),0),
		COALESCE((SELECT SUM(amount_cents) FROM cash_movements WHERE cash_session_id=c.id AND type='reforco'),0),
		COALESCE((SELECT SUM(amount_cents) FROM credit_payments WHERE cash_session_id=c.id AND method='cash'),0),
	COALESCE(SUM(CASE WHEN p.method='fiado' THEN p.amount_cents ELSE 0 END),0),
	COALESCE((SELECT SUM(amount_cents) FROM credit_payments WHERE cash_session_id=c.id),0)
		FROM cash_terminals t LEFT JOIN cash_sessions c ON c.terminal_id=t.id
		LEFT JOIN sales s ON s.cash_session_id=c.id AND s.status='completed'
		LEFT JOIN payments p ON p.sale_id=s.id
		WHERE (?='' OR t.id=?) GROUP BY t.id,t.name,c.id ORDER BY t.id,c.id DESC`
	rows, err := a.db.Query(query, terminalID, terminalID)
	if err != nil {
		http.Error(w, "Não foi possível consultar os relatórios de caixa", 500)
		return
	}
	defer rows.Close()
	type entry struct {
		TerminalID     int64  `json:"terminal_id"`
		TerminalName   string `json:"terminal_name"`
		SessionID      int64  `json:"session_id"`
		OpenedAt       string `json:"opened_at"`
		ClosedAt       string `json:"closed_at"`
		Status         string `json:"status"`
		Opening        int64  `json:"opening_amount_cents"`
		Closing        int64  `json:"closing_amount_cents"`
		Cash           int64  `json:"cash_received_cents"`
		Pix            int64  `json:"pix_received_cents"`
		Debit          int64  `json:"debit_received_cents"`
		Credit         int64  `json:"credit_received_cents"`
		Voucher        int64  `json:"voucher_received_cents"`
		Sangria        int64  `json:"sangria_cents"`
		Reforco        int64  `json:"reforco_cents"`
		CreditCash     int64  `json:"credit_cash_received_cents"`
		Fiado          int64  `json:"fiado_cents"`
		CreditReceived int64  `json:"credit_payments_received_cents"`
		ExpectedCash   int64  `json:"expected_cash_cents"`
	}
	out := []entry{}
	for rows.Next() {
		var v entry
		var openedAt, closedAt, status sql.NullString
		var sid sql.NullInt64
		if err := rows.Scan(&v.TerminalID, &v.TerminalName, &sid, &openedAt, &closedAt, &status, &v.Opening, &v.Closing, &v.Cash, &v.Pix, &v.Debit, &v.Credit, &v.Voucher, &v.Sangria, &v.Reforco, &v.CreditCash, &v.Fiado, &v.CreditReceived); err != nil {
			http.Error(w, "Erro ao ler relatório", 500)
			return
		}
		v.ExpectedCash = v.Opening + v.Cash + v.Reforco - v.Sangria + v.CreditCash
		if sid.Valid {
			v.SessionID = sid.Int64
		}
		if openedAt.Valid {
			v.OpenedAt = openedAt.String
		}
		if closedAt.Valid {
			v.ClosedAt = closedAt.String
		}
		if status.Valid {
			v.Status = status.String
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "Erro ao ler relatório", 500)
		return
	}
	jsonOut(w, 200, out)
}
