package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

type cashRequest struct {
	Action   string `json:"action"`
	Amount   int64  `json:"amount_cents"`
	Terminal string `json:"terminal_code"`
}

func (a *App) cash(w http.ResponseWriter, r *http.Request) {
	if err := ensureRodada3Tables(a.db); err != nil {
		http.Error(w, "Não foi possível preparar o caixa", 500)
		return
	}
	userID := requestUserID(a, r)
	terminalID, terminalName, err := resolveCashTerminal(a.db, terminalKey(r))
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	switch r.Method {
	case http.MethodGet:
		var id, opening int64
		var terminal, openedAt, operatorName string
		err = a.db.QueryRow(`SELECT cs.id,cs.terminal_code,cs.opened_at,cs.opening_amount_cents,COALESCE(u.display_name,'') FROM cash_sessions cs LEFT JOIN users u ON u.id=cs.opened_by WHERE cs.status='open' AND cs.terminal_id=? ORDER BY cs.id DESC LIMIT 1`, terminalID).Scan(&id, &terminal, &openedAt, &opening, &operatorName)
		if errors.Is(err, sql.ErrNoRows) {
			jsonOut(w, 200, map[string]any{"open": false, "terminal_id": terminalID, "terminal_code": terminalName})
			return
		}
		if err != nil {
			http.Error(w, "Erro ao consultar caixa", 500)
			return
		}
		totals, err := cashPaymentTotals(a.db, id)
		if err != nil {
			http.Error(w, "Erro ao calcular pagamentos do caixa", 500)
			return
		}
		sangria, reforco, creditCash, err := cashMovementTotals(a.db, id)
		if err != nil {
			http.Error(w, "Erro ao calcular sangrias/reforços do caixa", 500)
			return
		}
		jsonOut(w, 200, map[string]any{"open": true, "id": id, "terminal_id": terminalID, "terminal_code": terminal, "opened_at": openedAt, "operator_name": operatorName, "opening_amount_cents": opening, "cash_received_cents": totals["cash"], "pix_received_cents": totals["pix"], "debit_received_cents": totals["debit"], "credit_received_cents": totals["credit"], "voucher_received_cents": totals["voucher"], "sangria_cents": sangria, "reforco_cents": reforco, "credit_cash_received_cents": creditCash, "credit_payments_received_cents": creditReceivedTotal(a.db, id), "fiado_cents": totals["fiado"], "total_sales_cents": totals["cash"] + totals["pix"] + totals["debit"] + totals["credit"] + totals["voucher"] + totals["fiado"], "total_sales_received_cents": totals["cash"] + totals["pix"] + totals["debit"] + totals["credit"] + totals["voucher"], "expected_cash_cents": opening + totals["cash"] + reforco - sangria + creditCash})
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var req cashRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "JSON inválido", 400)
			return
		}
		if req.Amount < 0 || req.Amount > 1000000000000 {
			http.Error(w, "Valor inválido", 400)
			return
		}
		switch req.Action {
		case "open":
			tx, err := a.db.Begin()
			if err != nil {
				http.Error(w, "Erro ao abrir caixa", 500)
				return
			}
			defer tx.Rollback()
			var count int
			if err = tx.QueryRow(`SELECT COUNT(*) FROM cash_sessions WHERE status='open' AND terminal_id=?`, terminalID).Scan(&count); err != nil {
				http.Error(w, "Erro ao verificar caixa", 500)
				return
			}
			if count > 0 {
				http.Error(w, "Este terminal já possui um caixa aberto", 409)
				return
			}
			res, err := tx.Exec(`INSERT INTO cash_sessions(terminal_id,terminal_code,opened_by,opening_amount_cents,status) VALUES(?,?,?,?,'open')`, terminalID, terminalName, nullableUserID(userID), req.Amount)
			if err != nil {
				http.Error(w, "Não foi possível abrir caixa", 500)
				return
			}
			id, err := res.LastInsertId()
			if err != nil {
				http.Error(w, "Erro ao abrir caixa", 500)
				return
			}
			if err = tx.Commit(); err != nil {
				http.Error(w, "Erro ao confirmar abertura", 500)
				return
			}
			a.writeAudit(userID, "cash_opened", "cash_session", strconv.FormatInt(id, 10), fmt.Sprintf("%s aberto com fundo inicial de %d centavos", terminalName, req.Amount))
			jsonOut(w, 201, map[string]any{"open": true, "id": id, "terminal_id": terminalID, "terminal_code": terminalName, "opening_amount_cents": req.Amount})
		case "close":
			tx, err := a.db.Begin()
			if err != nil {
				http.Error(w, "Erro ao fechar caixa", 500)
				return
			}
			defer tx.Rollback()
			var id, opening int64
			err = tx.QueryRow(`SELECT id,opening_amount_cents FROM cash_sessions WHERE status='open' AND terminal_id=? ORDER BY id DESC LIMIT 1`, terminalID).Scan(&id, &opening)
			if errors.Is(err, sql.ErrNoRows) {
				http.Error(w, "Não há caixa aberto neste terminal", 409)
				return
			}
			if err != nil {
				http.Error(w, "Erro ao consultar caixa", 500)
				return
			}
			totals, err := cashPaymentTotals(tx, id)
			if err != nil {
				http.Error(w, "Erro ao calcular pagamentos do caixa", 500)
				return
			}
			sangria, reforco, creditCash, err := cashMovementTotals(tx, id)
			if err != nil {
				http.Error(w, "Erro ao calcular sangrias/reforços do caixa", 500)
				return
			}
			expected := opening + totals["cash"] + reforco - sangria + creditCash
			_, err = tx.Exec(`UPDATE cash_sessions SET closing_amount_cents=?,expected_amount_cents=?,difference_cents=?,closed_by=?,closed_at=CURRENT_TIMESTAMP,status='closed' WHERE id=? AND terminal_id=? AND status='open'`, req.Amount, expected, req.Amount-expected, nullableUserID(userID), id, terminalID)
			if err != nil {
				http.Error(w, "Não foi possível fechar caixa", 500)
				return
			}
			if err = tx.Commit(); err != nil {
				http.Error(w, "Erro ao confirmar fechamento", 500)
				return
			}
			a.writeAudit(userID, "cash_closed", "cash_session", strconv.FormatInt(id, 10), fmt.Sprintf("%s fechado: esperado %d, contado %d, diferença %d centavos (sangrias %d, reforços %d, fiado em dinheiro %d)", terminalName, expected, req.Amount, req.Amount-expected, sangria, reforco, creditCash))
			// Backup automático ao fechar: falha NÃO trava o fechamento;
			// fica registrada em /api/backup/status (last_error) e aqui.
			backupPath, _, backupErr := a.runBackup()
			backupError := ""
			if backupErr != nil {
				backupError = backupErr.Error()
			}
			jsonOut(w, 200, map[string]any{"open": false, "id": id, "terminal_id": terminalID, "terminal_code": terminalName, "opening_amount_cents": opening, "cash_received_cents": totals["cash"], "pix_received_cents": totals["pix"], "debit_received_cents": totals["debit"], "credit_received_cents": totals["credit"], "voucher_received_cents": totals["voucher"], "sangria_cents": sangria, "reforco_cents": reforco, "credit_cash_received_cents": creditCash, "credit_payments_received_cents": creditReceivedTotal(a.db, id), "fiado_cents": totals["fiado"], "total_sales_cents": totals["cash"] + totals["pix"] + totals["debit"] + totals["credit"] + totals["voucher"] + totals["fiado"], "total_sales_received_cents": totals["cash"] + totals["pix"] + totals["debit"] + totals["credit"] + totals["voucher"], "expected_cash_cents": expected, "counted_cash_cents": req.Amount, "difference_cents": req.Amount - expected, "backup_path": backupPath, "backup_error": backupError})
		default:
			http.Error(w, "Ação inválida", 400)
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Método não permitido", 405)
	}
}

// cashPaymentTotals excludes cancelled sales and keeps electronic payments out of the physical drawer.
func cashPaymentTotals(db interface {
	QueryRow(query string, args ...any) *sql.Row
}, sessionID int64) (map[string]int64, error) {
	var cash, pix, debit, credit, voucher, fiado int64
	err := db.QueryRow(`SELECT
		COALESCE(SUM(CASE WHEN p.method='cash' THEN p.amount_cents ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN p.method='pix' THEN p.amount_cents ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN p.method='debit' THEN p.amount_cents ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN p.method='credit' THEN p.amount_cents ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN p.method='voucher' THEN p.amount_cents ELSE 0 END),0),
	COALESCE(SUM(CASE WHEN p.method='fiado' THEN p.amount_cents ELSE 0 END),0)
	FROM payments p JOIN sales s ON s.id=p.sale_id WHERE s.cash_session_id=? AND s.status='completed'`, sessionID).Scan(&cash, &pix, &debit, &credit, &voucher, &fiado)
	if err != nil {
		return nil, err
	}
	return map[string]int64{"cash": cash, "pix": pix, "debit": debit, "credit": credit, "voucher": voucher, "fiado": fiado}, nil
}

// creditReceivedTotal soma recebimentos de fiado da sessão em todas as
// formas (o esperado em gaveta usa só a parte em dinheiro).
func creditReceivedTotal(db interface {
	QueryRow(query string, args ...any) *sql.Row
}, sessionID int64) int64 {
	var total int64
	_ = db.QueryRow(`SELECT COALESCE(SUM(amount_cents),0) FROM credit_payments WHERE cash_session_id=?`, sessionID).Scan(&total)
	return total
}
