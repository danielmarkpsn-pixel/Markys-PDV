package licenca

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"time"
)

func TestChaveValidaAtiva(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	codigo := CodigoMaquina("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if !strings.HasPrefix(codigo, "MK-") || len(codigo) != 17 {
		t.Fatalf("código da máquina inesperado: %q", codigo)
	}
	chave, err := GerarChave(priv, Payload{CodigoMaquina: codigo, Cliente: "Mercadinho do Zé"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(chave, "MKPDV-") {
		t.Fatalf("chave deveria começar com MKPDV-: %q", chave)
	}
	p, err := ValidarChave(pub, chave, codigo)
	if err != nil {
		t.Fatalf("chave válida deveria ativar: %v", err)
	}
	if p.Cliente != "Mercadinho do Zé" || p.Tipo != "completa" {
		t.Fatalf("payload inesperado: %+v", p)
	}
	// Colar com espaços/minúsculas também funciona.
	if _, err := ValidarChave(pub, " "+strings.ToLower(chave)+" ", codigo); err != nil {
		t.Fatalf("chave colada com espaços deveria ativar: %v", err)
	}
}

func TestChaveDeOutraMaquinaRecusa(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	chave, err := GerarChave(priv, Payload{CodigoMaquina: "MK-AAAA-BBBB-CCCC", Cliente: "Cliente A"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidarChave(pub, chave, "MK-DDDD-EEEE-FFFF"); err == nil {
		t.Fatal("chave de outra máquina deveria ser recusada")
	} else if !strings.Contains(err.Error(), "outro computador") {
		t.Fatalf("mensagem deveria explicar que é de outro computador: %v", err)
	}
}

func TestChaveAdulteradaRecusa(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	codigo := "MK-AAAA-BBBB-CCCC"
	chave, err := GerarChave(priv, Payload{CodigoMaquina: codigo, Cliente: "Cliente A"})
	if err != nil {
		t.Fatal(err)
	}
	// Troca um caractere no meio da chave.
	runes := []rune(chave)
	meio := len(runes) / 2
	if runes[meio] == 'A' {
		runes[meio] = 'B'
	} else {
		runes[meio] = 'A'
	}
	if _, err := ValidarChave(pub, string(runes), codigo); err == nil {
		t.Fatal("chave adulterada deveria ser recusada")
	}
	if _, err := ValidarChave(pub, "MKPDV-XXXX-YYYY", codigo); err == nil {
		t.Fatal("chave inventada deveria ser recusada")
	}
	if _, err := ValidarChave(pub, "qualquer coisa", codigo); err == nil {
		t.Fatal("texto qualquer deveria ser recusado")
	}
}

func TestCodigoSuporteValidadeEMaquina(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	codigo, err := GerarCodigoSuporte(priv, "MK-AAAA-BBBB-CCCC", time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(codigo, "MKSUP-") {
		t.Fatalf("código de suporte deveria começar com MKSUP-: %q", codigo)
	}
	p, err := ValidarCodigoSuporte(pub, codigo, "MK-AAAA-BBBB-CCCC", time.Now())
	if err != nil || p.Tipo != "suporte" {
		t.Fatalf("código válido recusado: %+v (%v)", p, err)
	}
	if _, err := ValidarCodigoSuporte(pub, codigo, "MK-DDDD-EEEE-FFFF", time.Now()); err == nil {
		t.Fatal("código de outra máquina deveria ser recusado")
	}
	if _, err := ValidarCodigoSuporte(pub, codigo, "MK-AAAA-BBBB-CCCC", time.Now().Add(25*time.Hour)); err == nil {
		t.Fatal("código expirado deveria ser recusado")
	}
}
