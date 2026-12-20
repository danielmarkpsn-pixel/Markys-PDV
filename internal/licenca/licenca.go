// Package licenca implementa a chave de ativação offline do MarKys PDV.
//
// A chave é um payload JSON assinado com Ed25519. O sistema embute só a
// chave PÚBLICA e valida tudo sem internet. A chave PRIVADA fica apenas com
// o vendedor (arquivo fora do repositório) e é usada pelo cmd/gerador-chave.
package licenca

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ChavePublicaB64 é a chave pública Ed25519 embutida no sistema.
// A privada correspondente NUNCA entra no repositório.
const ChavePublicaB64 = "0sUqtmJc+UIyY28uXE1xch7yNWmdLLjMsANaRMiQpN4="

const prefixo = "MKPDV-"
const prefixoSuporte = "MKSUP-"

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// Payload é o conteúdo assinado da chave de ativação.
type Payload struct {
	CodigoMaquina string `json:"m"`           // código da máquina do cliente (MK-XXXX-XXXX-XXXX)
	Cliente       string `json:"c"`           // nome do cliente
	EmitidaEm     string `json:"d"`           // data de emissão (AAAA-MM-DD)
	Tipo          string `json:"t"`           // "completa" (compra única) ou "suporte"
	Validade      string `json:"v,omitempty"` // só suporte: expiração RFC3339
}

// CodigoMaquina deriva um código curto e legível da impressão digital da
// máquina, para o cliente mandar no WhatsApp: MK-XXXX-XXXX-XXXX.
func CodigoMaquina(fingerprint string) string {
	raw, err := hex.DecodeString(fingerprint)
	if err != nil || len(raw) == 0 {
		sum := sha256.Sum256([]byte(fingerprint))
		raw = sum[:]
	}
	// 60 bits do hash: curto pra ditar, grande o bastante pra não colidir.
	enc := b32.EncodeToString(raw[:8]) // 13 caracteres base32
	enc = enc[:12]
	return "MK-" + enc[0:4] + "-" + enc[4:8] + "-" + enc[8:12]
}

// NormalizarCodigo limpa um código de máquina colado/digitado.
func NormalizarCodigo(codigo string) string {
	codigo = strings.ToUpper(strings.TrimSpace(codigo))
	codigo = strings.ReplaceAll(codigo, " ", "")
	return codigo
}

// GerarChave assina o payload com a chave privada e devolve a chave de
// ativação em formato colável, agrupado: MKPDV-XXXX-XXXX-...
func GerarChave(privada ed25519.PrivateKey, p Payload) (string, error) {
	return gerarAssinado(privada, p, prefixo)
}

func gerarAssinado(privada ed25519.PrivateKey, p Payload, prefixo string) (string, error) {
	if len(privada) != ed25519.PrivateKeySize {
		return "", errors.New("chave privada inválida")
	}
	p.CodigoMaquina = NormalizarCodigo(p.CodigoMaquina)
	if p.CodigoMaquina == "" {
		return "", errors.New("código da máquina é obrigatório")
	}
	if p.Tipo == "" {
		p.Tipo = "completa"
	}
	if p.EmitidaEm == "" {
		p.EmitidaEm = time.Now().Format("2006-01-02")
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	assinatura := ed25519.Sign(privada, payload)
	blob := append(append([]byte{}, payload...), assinatura...)
	enc := b32.EncodeToString(blob)
	var grupos []string
	for len(enc) > 4 {
		grupos = append(grupos, enc[:4])
		enc = enc[4:]
	}
	if enc != "" {
		grupos = append(grupos, enc)
	}
	return prefixo + strings.Join(grupos, "-"), nil
}

// ValidarChave confere a assinatura e o código da máquina, 100% offline.
// Devolve mensagens claras em português para mostrar ao cliente.
func ValidarChave(publica ed25519.PublicKey, chave, codigoMaquina string) (Payload, error) {
	p, err := validarAssinado(publica, chave, codigoMaquina, prefixo)
	if err != nil {
		return p, err
	}
	if p.Tipo != "completa" {
		return p, errors.New("Tipo de licença não reconhecido. Peça uma nova chave ao suporte MarKys.")
	}
	return p, nil
}

func validarAssinado(publica ed25519.PublicKey, chave, codigoMaquina, prefixo string) (Payload, error) {
	var p Payload
	limpa := strings.ToUpper(strings.TrimSpace(chave))
	limpa = strings.ReplaceAll(limpa, " ", "")
	limpa = strings.ReplaceAll(limpa, "\n", "")
	if !strings.HasPrefix(limpa, prefixo) {
		return p, errors.New("Esta chave não parece uma chave do MarKys PDV. Confira se copiou a chave inteira.")
	}
	enc := strings.ReplaceAll(strings.TrimPrefix(limpa, prefixo), "-", "")
	blob, err := b32.DecodeString(enc)
	if err != nil || len(blob) <= ed25519.SignatureSize {
		return p, errors.New("Chave inválida. Confira se copiou a chave inteira, sem faltar nenhum pedaço.")
	}
	payload := blob[:len(blob)-ed25519.SignatureSize]
	assinatura := blob[len(blob)-ed25519.SignatureSize:]
	if len(publica) != ed25519.PublicKeySize || !ed25519.Verify(publica, payload, assinatura) {
		return p, errors.New("Chave inválida ou adulterada. Peça uma nova chave ao suporte MarKys.")
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return p, errors.New("Chave inválida. Peça uma nova chave ao suporte MarKys.")
	}
	if NormalizarCodigo(p.CodigoMaquina) != NormalizarCodigo(codigoMaquina) {
		return p, fmt.Errorf("Esta chave foi gerada para outro computador (código %s). Envie o código desta máquina (%s) para receber a chave certa.", p.CodigoMaquina, NormalizarCodigo(codigoMaquina))
	}
	return p, nil
}

// GerarCodigoSuporte assina um código de suporte (MKSUP-...): autoriza criar
// ou promover o administrador master numa instalação específica, por tempo
// curto (o gerador limita a 24h). Mesma chave privada da licença; sem ela,
// ninguém cria master. Não existe senha universal.
func GerarCodigoSuporte(privada ed25519.PrivateKey, codigoMaquina string, validade time.Time) (string, error) {
	return gerarAssinado(privada, Payload{
		CodigoMaquina: codigoMaquina,
		Tipo:          "suporte",
		EmitidaEm:     time.Now().UTC().Format(time.RFC3339),
		Validade:      validade.UTC().Format(time.RFC3339),
	}, prefixoSuporte)
}

// ValidarCodigoSuporte confere assinatura, máquina, tipo e validade.
func ValidarCodigoSuporte(publica ed25519.PublicKey, codigo, codigoMaquina string, agora time.Time) (Payload, error) {
	p, err := validarAssinado(publica, codigo, codigoMaquina, prefixoSuporte)
	if err != nil {
		return p, err
	}
	if p.Tipo != "suporte" {
		return p, errors.New("Este código não é um código de suporte. Peça um novo ao suporte MarKys.")
	}
	validade, err := time.Parse(time.RFC3339, p.Validade)
	if err != nil {
		return p, errors.New("Código de suporte inválido. Peça um novo ao suporte MarKys.")
	}
	if !agora.Before(validade) {
		return p, errors.New("Código de suporte expirado. Peça um novo ao suporte MarKys (vale por até 24 horas).")
	}
	if validade.After(agora.Add(48 * time.Hour)) {
		return p, errors.New("Código de suporte com validade longa demais. Peça um novo ao suporte MarKys.")
	}
	return p, nil
}

// PublicaEmbutida devolve a chave pública embutida no sistema.
func PublicaEmbutida() ed25519.PublicKey {
	raw, err := base64.StdEncoding.DecodeString(ChavePublicaB64)
	if err != nil {
		return nil
	}
	return ed25519.PublicKey(raw)
}

// PrivadaDoArquivo lê a chave privada (seed Ed25519 em base64, uma linha;
// linhas começando com # são comentários) do conteúdo do arquivo do vendedor.
func PrivadaDoArquivo(conteudo string) (ed25519.PrivateKey, error) {
	for _, linha := range strings.Split(conteudo, "\n") {
		linha = strings.TrimSpace(linha)
		if linha == "" || strings.HasPrefix(linha, "#") {
			continue
		}
		seed, err := base64.StdEncoding.DecodeString(linha)
		if err != nil || len(seed) != ed25519.SeedSize {
			return nil, errors.New("arquivo de chave privada inválido")
		}
		return ed25519.NewKeyFromSeed(seed), nil
	}
	return nil, errors.New("arquivo de chave privada vazio")
}
