package main

import "net/http"

// PDV mobile remoto: o celular, no mesmo Wi-Fi, abre /mobile e cai direto
// na frente de caixa (web/mobile.html). O login marca a sessão como mobile
// (auth.go) e o authMiddleware limita essa sessão às rotas do caixa, com a
// venda caindo no mesmo caixa aberto no PC. Só rede local: o servidor já
// escuta em 0.0.0.0:2222 para a LAN; nada aqui expõe para a internet.
func mobilePage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Método não permitido", http.StatusMethodNotAllowed)
		return
	}
	page, err := assets.ReadFile("web/mobile.html")
	if err != nil {
		http.Error(w, "Página do caixa mobile indisponível", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(page)
}
