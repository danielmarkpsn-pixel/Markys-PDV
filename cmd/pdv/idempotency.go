package main

// Idempotência de venda e de pagamento de fiado (auditoria item 8).
//
// Problema confirmado no servidor real: POST /api/sales idêntico 2x criava
// 2 vendas e baixava o estoque 2x (retry de rede, clique duplo, duas abas);
// POST /api/credit/payments idêntico 2x registrava 2 pagamentos.
//
// Contrato com o front (campo opcional, mas recomendado):
//   - Enviar uma chave única por tentativa de finalização, gerada quando o
//     pagamento é aberto (ex.: crypto.randomUUID()) e REUSADA em qualquer
//     retry da MESMA finalização. Nova venda/pagamento = chave nova.
//   - Formas aceitas (equivalentes): header `Idempotency-Key: <chave>` ou
//     campo JSON `idempotency_key` no corpo de POST /api/sales e de
//     POST /api/credit/payments. Se os dois vierem, precisam ser iguais.
//   - Chave: 8 a 128 caracteres [A-Za-z0-9._:-] (UUID serve).
//   - Repetição com a mesma chave e os mesmos dados: o servidor devolve a
//     resposta original (mesmo id/número, status 201) com o header
//     `Idempotent-Replay: true` e `"duplicate":true` no JSON, sem gravar
//     nada de novo. Mesma chave com dados diferentes: 409.
//
// Sem chave (front antigo), o servidor ainda protege contra o envio
// duplicado imediato: um POST idêntico (mesmos dados, mesmo operador e
// mesmo terminal) dentro de idempotencyAutoWindow é tratado como repetição
// da operação anterior. Passada a janela, a venda/pagamento idêntico é
// aceito normalmente — venda igual seguida de outro cliente não é bloqueada.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Janela da proteção automática sem chave do cliente. Cobre clique duplo,
// Enter repetido e duas abas finalizando a mesma venda; uma venda legítima
// idêntica exige remontar o carrinho e reabrir o pagamento, o que leva mais
// que isso. Com chave do cliente não há janela: a repetição é reconhecida
// a qualquer tempo.
const idempotencyAutoWindow = 3 * time.Second

func ensureIdempotencyTable(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS idempotency_keys(
	scope TEXT NOT NULL,
	key TEXT NOT NULL,
	operator_id INTEGER,
	request_hash TEXT NOT NULL,
	response_status INTEGER NOT NULL,
	response_body TEXT NOT NULL,
	entity_id INTEGER NOT NULL DEFAULT 0,
	created_at_ms INTEGER NOT NULL,
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
	PRIMARY KEY(scope,key)
);`)
	return err
}

// idempotencyKeyFromRequest lê a chave do header e/ou do campo do corpo.
// Devolve ("", false) se a chave veio inválida ou divergente entre as vias.
func idempotencyKeyFromRequest(r *http.Request, bodyKey string) (string, bool) {
	headerKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	bodyKey = strings.TrimSpace(bodyKey)
	if headerKey != "" && bodyKey != "" && headerKey != bodyKey {
		return "", false
	}
	key := headerKey
	if key == "" {
		key = bodyKey
	}
	if key == "" {
		return "", true
	}
	if len(key) < 8 || len(key) > 128 {
		return "", false
	}
	for _, c := range key {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == ':'
		if !ok {
			return "", false
		}
	}
	return key, true
}

func idempotencyHash(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// saleIdempotencyHash resume os dados da venda de forma canônica (itens
// consolidados e pagamentos ordenados), para reconhecer a mesma venda
// mesmo se a ordem dos itens/pagamentos mudar no retry.
func saleIdempotencyHash(req SaleRequest, quantities map[string]float64) string {
	type item struct {
		Code     string  `json:"code"`
		Quantity float64 `json:"quantity"`
	}
	items := make([]item, 0, len(quantities))
	for code, qty := range quantities {
		items = append(items, item{code, qty})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Code < items[j].Code })
	payments := append([]PaymentRequest(nil), req.Payments...)
	sort.Slice(payments, func(i, j int) bool {
		if payments[i].Method != payments[j].Method {
			return payments[i].Method < payments[j].Method
		}
		return payments[i].Amount < payments[j].Amount
	})
	return idempotencyHash(map[string]any{
		"items": items, "payments": payments, "customer_id": req.CustomerID,
		"credit_due_date": req.CreditDueDate, "discount_cents": req.Discount,
	})
}

type idempotencyRecord struct {
	key      string // chave efetiva gravada (client:... ou auto:...)
	auto     bool   // true quando derivada pelo servidor (sem chave do front)
	hash     string
	status   int
	body     string
	entityID int64
}

// resolveIdempotency decide a chave efetiva: a do cliente quando enviada;
// senão, uma derivada dos dados+operador+terminal, válida só na janela
// curta anti-duplo-envio.
func resolveIdempotency(clientKey, scope, hash string, userID int64, terminal string) idempotencyRecord {
	if clientKey != "" {
		return idempotencyRecord{key: "client:" + clientKey, hash: hash}
	}
	auto := idempotencyHash(map[string]any{
		"scope": scope, "operator_id": userID, "terminal": terminal, "request_hash": hash,
	})
	return idempotencyRecord{key: "auto:" + auto, auto: true, hash: hash}
}

// lookupIdempotency procura uma operação já gravada com esta chave, dentro
// da transação da operação (atomicidade com a gravação). Devolve:
//   - (registro, true, nil): repetição — responder o replay, sem gravar nada
//   - (_, false, errConflict): mesma chave do cliente com dados diferentes
//   - (_, false, nil): pode prosseguir (sem registro, ou registro automático
//     fora da janela, já removido para a nova operação gravar o seu)
var errIdempotencyConflict = errors.New("idempotency key reused with different payload")

func lookupIdempotency(tx *sql.Tx, scope string, rec idempotencyRecord) (idempotencyRecord, bool, error) {
	var storedHash, body string
	var status int
	var entityID, createdMs int64
	err := tx.QueryRow(`SELECT request_hash,response_status,response_body,entity_id,created_at_ms
		FROM idempotency_keys WHERE scope=? AND key=?`, scope, rec.key).
		Scan(&storedHash, &status, &body, &entityID, &createdMs)
	if errors.Is(err, sql.ErrNoRows) {
		return rec, false, nil
	}
	if err != nil {
		return rec, false, err
	}
	if storedHash != rec.hash {
		return rec, false, errIdempotencyConflict
	}
	if rec.auto && time.Since(time.UnixMilli(createdMs)) > idempotencyAutoWindow {
		// Janela passou: é uma operação nova e legítima, mesmo idêntica.
		if _, err := tx.Exec(`DELETE FROM idempotency_keys WHERE scope=? AND key=?`, scope, rec.key); err != nil {
			return rec, false, err
		}
		return rec, false, nil
	}
	rec.status, rec.body, rec.entityID = status, body, entityID
	return rec, true, nil
}

func storeIdempotency(tx *sql.Tx, scope string, rec idempotencyRecord, userID int64, status int, body []byte, entityID int64) error {
	_, err := tx.Exec(`INSERT INTO idempotency_keys(scope,key,operator_id,request_hash,response_status,response_body,entity_id,created_at_ms)
		VALUES(?,?,?,?,?,?,?,?)`,
		scope, rec.key, nullableUserID(userID), rec.hash, status, string(body), entityID, time.Now().UnixMilli())
	return err
}

func isIdempotencyUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed: idempotency_keys")
}

// replayIdempotency responde a repetição com a resposta original gravada,
// marcando duplicate para o front poder avisar "já registrado".
func replayIdempotency(w http.ResponseWriter, rec idempotencyRecord) {
	body := []byte(rec.body)
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err == nil {
		decoded["duplicate"] = true
		if raw, err := json.Marshal(decoded); err == nil {
			body = raw
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Idempotent-Replay", "true")
	w.WriteHeader(rec.status)
	_, _ = w.Write(append(body, '\n'))
}

// replayAfterUniqueViolation cobre a corrida rara de duas requisições com a
// mesma chave gravando ao mesmo tempo: quem perde na PRIMARY KEY responde o
// replay da operação que venceu, em vez de erro 500. A transação perdedora
// já deve ter sofrido rollback (banco com 1 conexão).
func (a *App) replayAfterUniqueViolation(w http.ResponseWriter, scope string, rec idempotencyRecord) bool {
	tx, err := a.db.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	stored, found, err := lookupIdempotency(tx, scope, rec)
	if err != nil || !found {
		return false
	}
	_ = tx.Rollback()
	replayIdempotency(w, stored)
	return true
}

func writeJSONBody(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}
