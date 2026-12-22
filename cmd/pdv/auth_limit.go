package main

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Limite de tentativas de senha: o servidor escuta na rede local (Wi-Fi da
// loja), então login e confirmação de gerente não podem aceitar chute de
// senha ilimitado. Depois de authMaxFailures erros seguidos para o mesmo
// usuário+origem, bloqueia por authLockout. Acerto zera a contagem.
const (
	authMaxFailures = 8
	authLockout     = 5 * time.Minute
	authWindow      = 15 * time.Minute
)

type authAttempt struct {
	failures    int
	firstAt     time.Time
	blockedTill time.Time
}

var authAttempts = struct {
	sync.Mutex
	items map[string]*authAttempt
}{items: map[string]*authAttempt{}}

func authAttemptKey(scope string, r *http.Request, username string) string {
	ip := ""
	if r != nil {
		ip = r.RemoteAddr
		if host, _, err := net.SplitHostPort(ip); err == nil {
			ip = host
		}
	}
	return scope + "|" + ip + "|" + strings.ToLower(strings.TrimSpace(username))
}

// authBlocked informa se a chave está em bloqueio agora.
func authBlocked(key string) bool {
	authAttempts.Lock()
	defer authAttempts.Unlock()
	a := authAttempts.items[key]
	return a != nil && time.Now().Before(a.blockedTill)
}

func authRecordFailure(key string) {
	authAttempts.Lock()
	defer authAttempts.Unlock()
	now := time.Now()
	a := authAttempts.items[key]
	if a == nil || now.Sub(a.firstAt) > authWindow {
		a = &authAttempt{firstAt: now}
		authAttempts.items[key] = a
	}
	a.failures++
	if a.failures >= authMaxFailures {
		a.blockedTill = now.Add(authLockout)
		a.failures = 0
		a.firstAt = now
	}
	// Poda ocasional pra mapa não crescer sem limite na LAN.
	if len(authAttempts.items) > 4096 {
		for k, v := range authAttempts.items {
			if now.Sub(v.firstAt) > authWindow && now.After(v.blockedTill) {
				delete(authAttempts.items, k)
			}
		}
	}
}

func authRecordSuccess(key string) {
	authAttempts.Lock()
	defer authAttempts.Unlock()
	delete(authAttempts.items, key)
}

const authBlockedMessage = "Muitas tentativas de senha. Aguarde alguns minutos e tente de novo."
