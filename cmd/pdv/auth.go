package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type sessionInfo struct {
	userID    int64
	companyID int64
	expires   time.Time
	mobile    bool
}

var sessionStore = struct {
	sync.Mutex
	items map[string]sessionInfo
}{items: map[string]sessionInfo{}}

type authUser struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	Active      bool   `json:"active"`
	CreatedAt   string `json:"created_at"`
	CompanyID   int64  `json:"company_id"`
	GlobalAdmin bool   `json:"global_admin"`
}

func passwordHash(password string) (string, error) {
	if len(password) < 10 || len(password) > 256 {
		return "", errors.New("A senha deve ter entre 10 e 256 caracteres")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	const iterations = 210000
	u := pbkdf2SHA256([]byte(password), salt, iterations, 32)
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", iterations, base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(u)), nil
}
func pbkdf2SHA256(password, salt []byte, iterations, keyLen int) []byte {
	out := make([]byte, 0, keyLen)
	for block := uint32(1); len(out) < keyLen; block++ {
		mac := hmac.New(sha256.New, password)
		_, _ = mac.Write(salt)
		_, _ = mac.Write([]byte{byte(block >> 24), byte(block >> 16), byte(block >> 8), byte(block)})
		u := mac.Sum(nil)
		t := append([]byte(nil), u...)
		for i := 1; i < iterations; i++ {
			mac = hmac.New(sha256.New, password)
			_, _ = mac.Write(u)
			u = mac.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}
func verifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 100000 || iterations > 1000000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) < 16 {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(expected) != 32 {
		return false
	}
	actual := pbkdf2SHA256([]byte(password), salt, iterations, len(expected))
	return hmac.Equal(actual, expected)
}
func (a *App) authStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", 405)
		return
	}
	rawCompanyID := r.URL.Query().Get("company_id")
	id, err := parseCompanyID(rawCompanyID)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if rawCompanyID == "" {
		if cookie, e := r.Cookie("markys_session"); e == nil {
			sessionStore.Lock()
			session, ok := sessionStore.items[cookie.Value]
			sessionStore.Unlock()
			if ok {
				id = session.companyID
			}
		}
	}
	app, err := a.appForCompany(id)
	if err != nil {
		http.Error(w, err.Error(), 403)
		return
	}
	var count int
	if err := app.db.QueryRow("SELECT COUNT(*) FROM users").Scan(&count); err != nil {
		http.Error(w, "Database error", 500)
		return
	}
	current := app.currentUser(r)
	jsonOut(w, 200, map[string]any{"setup_required": count == 0, "authenticated": current != nil, "user": current, "company_id": id, "machine_blocked": a.machineBlocked()})
}
func (a *App) authSetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", 405)
		return
	}
	// Primeiro acesso autossuficiente: cria o GERENTE do cliente (nunca
	// master) e grava o nome da loja. Master só via código de suporte
	// assinado (POST /api/auth/support-master). Instalação existente
	// (count>0) não muda: setup continua bloqueado.
	var req struct {
		CompanyID   int64  `json:"company_id"`
		StoreName   string `json:"store_name"`
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
		Role        string `json:"role"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.CompanyID > 0 {
		masterUser := a.currentUser(r)
		if masterUser == nil || !masterUser.GlobalAdmin {
			http.Error(w, "Somente o administrador master pode configurar o primeiro acesso desta empresa", 403)
			return
		}
	}
	app, err := a.appForCompany(req.CompanyID)
	if err != nil {
		http.Error(w, err.Error(), 403)
		return
	}
	var count int
	if err := app.db.QueryRow("SELECT COUNT(*) FROM users").Scan(&count); err != nil {
		http.Error(w, "Database error", 500)
		return
	}
	if count != 0 {
		http.Error(w, "A configuração inicial desta empresa já foi concluída", 409)
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	req.StoreName = strings.TrimSpace(req.StoreName)
	if req.Username == "" {
		req.Username = "gerente"
	}
	if len(req.Username) < 3 || len(req.Username) > 64 || req.DisplayName == "" || len(req.DisplayName) > 120 || len(req.StoreName) > 180 {
		http.Error(w, "Informe nome da loja, nome do gerente e usuário (3 a 64 caracteres)", 400)
		return
	}
	hash, err := passwordHash(req.Password)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	_, _ = ensureLicenseState(a.licenseDB(), time.Now())
	res, err := app.db.Exec("INSERT INTO users(username,password_hash,display_name,role,active) VALUES(?,?,?,'manager',1)", req.Username, hash, req.DisplayName)
	if err != nil {
		http.Error(w, "Não foi possível criar o gerente; o usuário pode já existir", 409)
		return
	}
	id, _ := res.LastInsertId()
	if req.StoreName != "" {
		_, _ = app.db.Exec("INSERT INTO store_settings(id,trade_name) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET trade_name=excluded.trade_name,updated_at=CURRENT_TIMESTAMP", req.StoreName)
	}
	app.writeAudit(id, "initial_manager_created", "user", strconv.FormatInt(id, 10), "Gerente inicial configurado para a loja "+req.StoreName)
	app.createSession(w, id, req.CompanyID)
	jsonOut(w, 201, map[string]any{"ok": true, "store_name": req.StoreName, "user": authUser{ID: id, Username: req.Username, DisplayName: req.DisplayName, Role: "manager", Active: true, CompanyID: req.CompanyID, GlobalAdmin: false}})
}

// authRecoverAdmin era a recuperação local sem código; agora exige o código
// de suporte assinado (mesmo caminho do /api/auth/support-master), para não
// existir criação de master sem a chave privada do vendedor.
func (a *App) authRecoverAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Método não permitido", 405)
		return
	}
	var req struct {
		Code        string `json:"code"`
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		http.Error(w, "A recuperação do administrador master exige o código de suporte assinado. Peça o código ao suporte MarKys informando o código desta máquina.", http.StatusForbidden)
		return
	}
	user, status, err := a.createOrPromoteMaster(req.Code, req.Username, req.DisplayName, req.Password)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	a.createSession(w, user.ID, 0)
	jsonOut(w, 200, map[string]any{"ok": true, "message": "Acesso master recuperado com código de suporte.", "user": user})
}

func (a *App) authLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", 405)
		return
	}
	var req struct {
		CompanyID int64  `json:"company_id"`
		Username  string `json:"username"`
		Password  string `json:"password"`
		Mobile    bool   `json:"mobile"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	attemptKey := authAttemptKey("login", r, req.Username)
	if authBlocked(attemptKey) {
		http.Error(w, authBlockedMessage, http.StatusTooManyRequests)
		return
	}
	app, err := a.appForCompany(req.CompanyID)
	if err != nil {
		http.Error(w, err.Error(), 403)
		return
	}
	var u authUser
	var hash string
	var active int
	err = app.db.QueryRow("SELECT id,username,display_name,role,active,created_at,password_hash FROM users WHERE username=? COLLATE NOCASE", strings.TrimSpace(req.Username)).Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &active, &u.CreatedAt, &hash)
	if err != nil || active != 1 || !verifyPassword(req.Password, hash) {
		authRecordFailure(attemptKey)
		http.Error(w, "Usuário ou senha inválidos, ou usuário inativo", 401)
		return
	}
	authRecordSuccess(attemptKey)
	// Celular é frente de caixa: quem não opera caixa não entra pelo mobile.
	if req.Mobile && u.Role != "cashier" && u.Role != "manager" && u.Role != "admin" {
		http.Error(w, "Seu perfil não opera o caixa pelo celular. Use o computador.", 403)
		return
	}
	u.Active = true
	u.CompanyID = req.CompanyID
	u.GlobalAdmin = (u.Role == "admin" && req.CompanyID == 0)
	app.createSessionMode(w, u.ID, req.CompanyID, req.Mobile)
	app.writeAudit(u.ID, "login", "user", strconv.FormatInt(u.ID, 10), "Login realizado")
	jsonOut(w, 200, map[string]any{"ok": true, "user": u})
}

// verifyManagerCredentials confere usuário/senha de gerente ou admin.
// Usado nas travas de sangria e desconto: a credencial vai na própria
// requisição e é conferida no servidor, não só na tela.
func (a *App) verifyManagerCredentials(username, password string) (int64, bool) {
	attemptKey := authAttemptKey("manager", nil, username)
	if authBlocked(attemptKey) {
		return 0, false
	}
	var id int64
	var hash, role string
	var active int
	err := a.db.QueryRow("SELECT id,password_hash,role,active FROM users WHERE username=? COLLATE NOCASE", strings.TrimSpace(username)).Scan(&id, &hash, &role, &active)
	if err != nil || active != 1 || (role != "manager" && role != "admin") || !verifyPassword(password, hash) {
		authRecordFailure(attemptKey)
		return 0, false
	}
	authRecordSuccess(attemptKey)
	return id, true
}
func isManagerRole(role string) bool { return role == "manager" || role == "admin" }

func (a *App) authManagerVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", 405)
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if authBlocked(authAttemptKey("manager", nil, req.Username)) {
		http.Error(w, authBlockedMessage, http.StatusTooManyRequests)
		return
	}
	if _, ok := a.verifyManagerCredentials(req.Username, req.Password); !ok {
		if authBlocked(authAttemptKey("manager", nil, req.Username)) {
			http.Error(w, authBlockedMessage, http.StatusTooManyRequests)
			return
		}
		http.Error(w, "Credenciais de gerente inválidas", 401)
		return
	}
	a.writeAudit(requestUserID(a, r), "manager_item_cancel_authorized", "sale_item", "", "Cancelamento de item autorizado por gerente")
	jsonOut(w, 200, map[string]any{"ok": true})
}
func (a *App) authLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", 405)
		return
	}
	if c, err := r.Cookie("markys_session"); err == nil {
		sessionStore.Lock()
		delete(sessionStore.items, c.Value)
		sessionStore.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "markys_session", Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	jsonOut(w, 200, map[string]any{"ok": true})
}
func (a *App) createSession(w http.ResponseWriter, userID int64, companyID int64) {
	a.createSessionMode(w, userID, companyID, false)
}
func (a *App) createSessionMode(w http.ResponseWriter, userID int64, companyID int64, mobile bool) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	expires := time.Now().Add(12 * time.Hour)
	sessionStore.Lock()
	sessionStore.items[token] = sessionInfo{userID: userID, companyID: companyID, expires: expires, mobile: mobile}
	sessionStore.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "markys_session", Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: expires, MaxAge: 43200})
}
func (a *App) currentUser(r *http.Request) *authUser {
	c, err := r.Cookie("markys_session")
	if err != nil {
		return nil
	}
	sessionStore.Lock()
	s, ok := sessionStore.items[c.Value]
	if ok && time.Now().After(s.expires) {
		delete(sessionStore.items, c.Value)
		ok = false
	}
	sessionStore.Unlock()
	if !ok || s.companyID != a.companyID {
		return nil
	}
	var u authUser
	var active int
	if err := a.db.QueryRow("SELECT id,username,display_name,role,active,created_at FROM users WHERE id=?", s.userID).Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &active, &u.CreatedAt); err != nil || active != 1 {
		return nil
	}
	u.Active = true
	u.CompanyID = s.companyID
	u.GlobalAdmin = (u.Role == "admin" && s.companyID == 0)
	return &u
}
func (a *App) users(w http.ResponseWriter, r *http.Request) {
	u := a.currentUser(r)
	if u == nil || (u.Role != "admin" && u.Role != "manager") {
		http.Error(w, "Acesso negado", 403)
		return
	}
	switch r.Method {
	case http.MethodGet:
		rows, err := a.db.Query("SELECT id,username,display_name,role,active,created_at FROM users ORDER BY id")
		if err != nil {
			http.Error(w, "Database error", 500)
			return
		}
		defer rows.Close()
		out := []authUser{}
		for rows.Next() {
			var v authUser
			var active int
			if err := rows.Scan(&v.ID, &v.Username, &v.DisplayName, &v.Role, &active, &v.CreatedAt); err != nil {
				http.Error(w, "Read error", 500)
				return
			}
			v.Active = active == 1
			out = append(out, v)
		}
		if err := rows.Err(); err != nil {
			http.Error(w, "Read error", 500)
			return
		}
		jsonOut(w, 200, out)
	case http.MethodPost:
		var req struct {
			Username    string `json:"username"`
			DisplayName string `json:"display_name"`
			Role        string `json:"role"`
			Password    string `json:"password"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		req.Username = strings.TrimSpace(req.Username)
		req.DisplayName = strings.TrimSpace(req.DisplayName)
		if len(req.Username) < 3 || len(req.Username) > 64 || req.DisplayName == "" || len(req.DisplayName) > 120 {
			http.Error(w, "Informe usuário e nome válidos", 400)
			return
		}
		if req.Role != "admin" && req.Role != "manager" && req.Role != "cashier" && req.Role != "stockkeeper" {
			http.Error(w, "Perfil inválido", 400)
			return
		}
		if req.Role == "admin" && !u.GlobalAdmin {
			http.Error(w, "Somente o administrador master pode criar outro administrador. Para o cliente, crie o acesso como gerente.", 403)
			return
		}
		hash, err := passwordHash(req.Password)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		res, err := a.db.Exec("INSERT INTO users(username,password_hash,display_name,role,active) VALUES(?,?,?,?,1)", req.Username, hash, req.DisplayName, req.Role)
		if err != nil {
			http.Error(w, "Não foi possível criar usuário; nome pode já existir", 409)
			return
		}
		id, _ := res.LastInsertId()
		a.writeAudit(u.ID, "user_created", "user", strconv.FormatInt(id, 10), "Criado usuário "+req.Username+" com perfil "+req.Role)
		jsonOut(w, 201, map[string]any{"id": id, "username": req.Username, "display_name": req.DisplayName, "role": req.Role, "active": true})
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Method not allowed", 405)
	}
}
func (a *App) userStatus(w http.ResponseWriter, r *http.Request) {
	u := a.currentUser(r)
	if u == nil || (u.Role != "admin" && u.Role != "manager") {
		http.Error(w, "Acesso negado", 403)
		return
	}
	if r.Method != http.MethodPatch {
		w.Header().Set("Allow", "PATCH")
		http.Error(w, "Method not allowed", 405)
		return
	}
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "ID inválido", 400)
		return
	}
	var req struct {
		Active bool `json:"active"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if u.Role == "manager" {
		var targetRole string
		if err := a.db.QueryRow("SELECT role FROM users WHERE id=?", id).Scan(&targetRole); err != nil {
			http.Error(w, "Usuário não encontrado", 404)
			return
		}
		if targetRole == "admin" {
			http.Error(w, "Gerente não altera conta de administrador", 403)
			return
		}
	}
	if id == u.ID && !req.Active {
		http.Error(w, "Não é possível desativar a própria conta", 409)
		return
	}
	res, err := a.db.Exec("UPDATE users SET active=? WHERE id=?", boolInt(req.Active), id)
	if err != nil {
		http.Error(w, "Database error", 500)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		http.Error(w, "Usuário não encontrado", 404)
		return
	}
	a.writeAudit(u.ID, "user_status_changed", "user", strconv.FormatInt(id, 10), fmt.Sprintf("active=%t", req.Active))
	jsonOut(w, 200, map[string]any{"ok": true, "id": id, "active": req.Active})
}
func (a *App) userRole(w http.ResponseWriter, r *http.Request) {
	u := a.currentUser(r)
	if u == nil || (u.Role != "admin" && u.Role != "manager") {
		http.Error(w, "Acesso negado", 403)
		return
	}
	if r.Method != http.MethodPatch {
		w.Header().Set("Allow", "PATCH")
		http.Error(w, "Método não permitido", 405)
		return
	}
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "ID inválido", 400)
		return
	}
	var req struct {
		Role string `json:"role"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Role != "admin" && req.Role != "manager" && req.Role != "cashier" && req.Role != "stockkeeper" {
		http.Error(w, "Perfil inválido", 400)
		return
	}
	if req.Role == "admin" && !u.GlobalAdmin {
		http.Error(w, "Somente o administrador master pode conceder o perfil de administrador", 403)
		return
	}
	if id == u.ID && req.Role != u.Role {
		http.Error(w, "Não é permitido alterar o próprio perfil", 409)
		return
	}
	var oldRole string
	var active int
	if err := a.db.QueryRow("SELECT role,active FROM users WHERE id=?", id).Scan(&oldRole, &active); err != nil {
		http.Error(w, "Usuário não encontrado", 404)
		return
	}
	if u.Role == "manager" && oldRole == "admin" {
		http.Error(w, "Gerente não altera conta de administrador", 403)
		return
	}
	if active == 1 && oldRole == "admin" && req.Role != "admin" {
		var admins int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM users WHERE role='admin' AND active=1").Scan(&admins); err != nil {
			http.Error(w, "Não foi possível validar administradores ativos", 500)
			return
		}
		if admins <= 1 {
			http.Error(w, "A empresa precisa manter pelo menos um administrador ativo", 409)
			return
		}
	}
	res, err := a.db.Exec("UPDATE users SET role=? WHERE id=?", req.Role, id)
	if err != nil {
		http.Error(w, "Não foi possível alterar o perfil", 500)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		http.Error(w, "Usuário não encontrado", 404)
		return
	}
	a.writeAudit(u.ID, "user_role_changed", "user", strconv.FormatInt(id, 10), fmt.Sprintf("Perfil alterado de %s para %s", oldRole, req.Role))
	jsonOut(w, 200, map[string]any{"ok": true, "id": id, "role": req.Role})
}

func (a *App) userPasswordReset(w http.ResponseWriter, r *http.Request) {
	u := a.currentUser(r)
	if u == nil || (u.Role != "admin" && u.Role != "manager") {
		http.Error(w, "Acesso negado", 403)
		return
	}
	if r.Method != http.MethodPatch {
		w.Header().Set("Allow", "PATCH")
		http.Error(w, "Método não permitido", 405)
		return
	}
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "ID inválido", 400)
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	hash, err := passwordHash(req.Password)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var username, targetRole string
	if err := a.db.QueryRow("SELECT username,role FROM users WHERE id=?", id).Scan(&username, &targetRole); err != nil {
		http.Error(w, "Usuário não encontrado", 404)
		return
	}
	if u.Role == "manager" && targetRole == "admin" {
		http.Error(w, "Gerente não redefine senha de administrador", 403)
		return
	}
	if _, err := a.db.Exec("UPDATE users SET password_hash=? WHERE id=?", hash, id); err != nil {
		http.Error(w, "Não foi possível redefinir a senha", 500)
		return
	}
	exceptToken := ""
	if cookie, err := r.Cookie("markys_session"); err == nil {
		exceptToken = cookie.Value
	}
	sessionStore.Lock()
	for token, session := range sessionStore.items {
		if session.userID == id && token != exceptToken {
			delete(sessionStore.items, token)
		}
	}
	sessionStore.Unlock()
	a.writeAudit(u.ID, "user_password_reset", "user", strconv.FormatInt(id, 10), "Senha redefinida por administrador para "+username+"; demais sessões encerradas")
	jsonOut(w, 200, map[string]any{"ok": true, "id": id})
}

func requestUserID(a *App, r *http.Request) int64 {
	if u := a.currentUser(r); u != nil {
		return u.ID
	}
	return 0
}
func nullableUserID(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}
func (a *App) writeAudit(userID int64, action, entity, id, details string) {
	_, _ = a.db.Exec("INSERT INTO audit_log(user_id,action,entity_type,entity_id,details) VALUES(?,?,?,?,?)", nullableUserID(userID), action, entity, id, details)
}
func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		http.Error(w, "JSON inválido", 400)
		return false
	}
	if err := d.Decode(&struct{}{}); err != io.EOF {
		http.Error(w, "JSON inválido", 400)
		return false
	}
	return true
}

func (a *App) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if !strings.HasPrefix(p, "/api/") || p == "/api/health" || p == "/api/auth/status" || p == "/api/auth/companies" || p == "/api/auth/setup" || p == "/api/auth/login" || p == "/api/auth/recover-admin" || p == "/api/auth/support-master" || p == "/api/auth/logout" || p == "/api/auth/manager-verify" || p == "/api/license/status" || p == "/api/license/activate" {
			next.ServeHTTP(w, r)
			return
		}
		u := a.currentUser(r)
		if u == nil {
			http.Error(w, "Autenticação necessária", http.StatusUnauthorized)
			return
		}
		if sessionMobile(r) {
			// Papel manda também no celular: estoquista não vira caixa.
			if u.Role != "cashier" && u.Role != "manager" && u.Role != "admin" {
				http.Error(w, "Seu perfil não opera o caixa pelo celular. Use o computador.", 403)
				return
			}
			// PDV mobile remoto: sessão do celular só opera a frente de caixa,
			// mesmo logado como gerente/master.
			allowed := p == "/api/products/search" && r.Method == http.MethodGet || p == "/api/products" && r.Method == http.MethodGet || p == "/api/sales" && r.Method == http.MethodPost || p == "/api/cash" && (r.Method == http.MethodGet || r.Method == http.MethodPost) || p == "/api/pix/payload" && r.Method == http.MethodGet || p == "/api/customers" && (r.Method == http.MethodGet || r.Method == http.MethodPost) || p == "/api/credit" && r.Method == http.MethodPost || p == "/api/company/branding" && r.Method == http.MethodGet
			if !allowed {
				http.Error(w, "No celular só a frente de caixa está disponível. Use o computador para o restante do sistema.", 403)
				return
			}
			// Venda do celular cai no mesmo caixa aberto no PC (terminal da
			// sessão aberta mais recente), sem abrir caixa separado.
			var deviceKey string
			if err := a.db.QueryRow(`SELECT t.device_key FROM cash_sessions cs JOIN cash_terminals t ON t.id=cs.terminal_id WHERE cs.status='open' ORDER BY cs.id DESC LIMIT 1`).Scan(&deviceKey); err == nil && deviceKey != "" {
				r.Header.Set("X-PDV-Terminal", deviceKey)
			}
			next.ServeHTTP(w, r)
			return
		}
		if p == "/api/company/branding" && r.Method == http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		switch routeAccess(p) {
		case accessMaster:
			if !u.GlobalAdmin {
				http.Error(w, "Somente o administrador master pode acessar esta área", 403)
				return
			}
			next.ServeHTTP(w, r)
			return
		case accessAdmin:
			if u.Role != "admin" {
				http.Error(w, "Acesso negado", 403)
				return
			}
			next.ServeHTTP(w, r)
			return
		case accessManagerAdmin:
			if u.Role != "admin" && u.Role != "manager" {
				http.Error(w, "Acesso negado", 403)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		switch u.Role {
		case "admin", "manager":
			next.ServeHTTP(w, r)
		case "cashier":
			if p == "/api/cash" && (r.Method == http.MethodGet || r.Method == http.MethodPost) || p == "/api/cash/movements" && (r.Method == http.MethodGet || r.Method == http.MethodPost) || p == "/api/sales" && r.Method == http.MethodPost || p == "/api/products" && r.Method == http.MethodGet || p == "/api/products/search" && r.Method == http.MethodGet || p == "/api/pix/payload" && r.Method == http.MethodGet || p == "/api/credit" && (r.Method == http.MethodGet || r.Method == http.MethodPost) || p == "/api/credit/payments" && r.Method == http.MethodPost || p == "/api/categories" && r.Method == http.MethodGet || p == "/api/suppliers" && r.Method == http.MethodGet || p == "/api/customers" && (r.Method == http.MethodGet || r.Method == http.MethodPost) || p == "/api/quotes" {
				next.ServeHTTP(w, r)
				return
			}
			http.Error(w, "Seu perfil não permite esta operação", 403)
		case "stockkeeper":
			if p == "/api/products" || p == "/api/products/search" && r.Method == http.MethodGet || p == "/api/categories" || p == "/api/suppliers" || p == "/api/stock-movements" || p == "/api/reports/stock.csv" || p == "/api/reports/movements.csv" {
				next.ServeHTTP(w, r)
				return
			}
			http.Error(w, "Seu perfil não permite esta operação", 403)
		default:
			http.Error(w, "Perfil sem permissões", 403)
		}
	})
}

func sessionMobile(r *http.Request) bool {
	c, err := r.Cookie("markys_session")
	if err != nil {
		return false
	}
	sessionStore.Lock()
	defer sessionStore.Unlock()
	s, ok := sessionStore.items[c.Value]
	return ok && s.mobile && time.Now().Before(s.expires)
}
