package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"example.com/markys-pdv/internal/licenca"
)

// Âncora de licença FORA do banco de dados.
//
// O estado do teste (início e maior data vista) também mora num arquivo no
// diretório de configuração do usuário (%AppData%\MarKysPDV no Windows),
// fora da pasta de dados/backup do sistema. Assim:
//   - backup do banco do dia 1 restaurado depois NÃO rejuvenesce o teste;
//   - apagar o banco NÃO reinicia o teste (a âncora mantém o início);
//   - apagar a âncora com o banco presente não ganha nada (ela é recriada
//     a partir do banco).
//
// Regra de combinação banco × âncora: vale o início de teste MAIS ANTIGO e
// a maior data vista (last_seen) MAIOR entre os dois. Ativação por chave e
// instalação legada liberam pra sempre, independente da âncora.
//
// Limitação residual (licença offline, sem servidor): apagar banco E âncora
// ao mesmo tempo é indistinguível de uma instalação nova de verdade — mas
// a pessoa perde todos os dados cadastrados no processo.

type licenseAnchor struct {
	TrialStartedAt string `json:"trial_started_at"`
	LastSeenAt     string `json:"last_seen_at"`
	MachineCode    string `json:"machine_code"`
	Activated      bool   `json:"activated"`
	HMAC           string `json:"hmac"`
}

// licenseAnchorPathOverride lets tests point the anchor at a temp file so
// they never write to the real user config directory.
var licenseAnchorPathOverride string

func licenseAnchorPath() (string, error) {
	if licenseAnchorPathOverride != "" {
		return licenseAnchorPathOverride, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "MarKysPDV", "licenca-ancora.json"), nil
}

func anchorSecret() []byte {
	sum := sha256.Sum256([]byte("MarKysPDV-licenca-ancora-v1|" + machineFingerprint()))
	return sum[:]
}

func (a licenseAnchor) sign() string {
	mac := hmac.New(sha256.New, anchorSecret())
	activated := "0"
	if a.Activated {
		activated = "1"
	}
	mac.Write([]byte(a.TrialStartedAt + "|" + a.LastSeenAt + "|" + a.MachineCode + "|" + activated))
	return hex.EncodeToString(mac.Sum(nil))
}

// loadLicenseAnchor returns the anchor, whether it exists, and whether it is
// tampered/unreadable. A missing anchor is normal (first run); a tampered
// one fails closed for the trial (never for activated/legacy installs).
func loadLicenseAnchor() (anchor licenseAnchor, exists bool, tampered bool) {
	path, err := licenseAnchorPath()
	if err != nil {
		return anchor, false, false
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return anchor, false, false
	}
	if err != nil {
		return anchor, true, true
	}
	if err := json.Unmarshal(raw, &anchor); err != nil {
		return anchor, true, true
	}
	if anchor.MachineCode != licenca.CodigoMaquina(machineFingerprint()) {
		return anchor, true, true
	}
	if !hmac.Equal([]byte(anchor.HMAC), []byte(anchor.sign())) {
		return anchor, true, true
	}
	return anchor, true, false
}

func saveLicenseAnchor(st licenseState) {
	path, err := licenseAnchorPath()
	if err != nil {
		return
	}
	anchor := licenseAnchor{
		TrialStartedAt: st.TrialStartedAt.UTC().Format(time.RFC3339),
		LastSeenAt:     st.LastSeenAt.UTC().Format(time.RFC3339),
		MachineCode:    licenca.CodigoMaquina(machineFingerprint()),
		Activated:      st.activated(),
	}
	anchor.HMAC = anchor.sign()
	raw, err := json.MarshalIndent(anchor, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func parseAnchorTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}
