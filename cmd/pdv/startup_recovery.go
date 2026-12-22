package main

// Recuperação de abertura (auditoria item 14): banco corrompido ou porta
// ocupada fazia a janela nem abrir, sem mensagem visível. Aqui ficam as
// peças testáveis dessa correção:
//
//   - integrity_check na abertura, antes de qualquer escrita no banco;
//   - banco corrompido NUNCA é apagado: cópia datada preservada ao lado,
//     original intocado, e o servidor se recusa a abrir por cima dele;
//   - se houver backup automático válido, a mensagem diz de quando ele é
//     e a restauração só acontece com pedido explícito do usuário na tela
//     de recuperação (PDV_RECUPERAR_BACKUP=1, ver desktop_windows.go);
//   - porta ocupada vira mensagem clara em português;
//   - erro fatal do servidor sai com o marcador fatalMarker para a janela
//     (processo pai) mostrar o texto ao usuário em vez de sumir.

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const supportWhatsApp = "(92) 98474-9921"

// fatalMarker prefixa a última linha do servidor quando ele não consegue
// abrir. A janela captura a saída do processo filho e mostra o texto que
// vem depois do marcador.
const fatalMarker = "MARKYS-ERRO-FATAL: "

// corruptMessagePrefix identifica a mensagem de banco corrompido; a janela
// só oferece o botão de restaurar backup quando o erro é esse (nunca num
// erro de porta, por exemplo).
const corruptMessagePrefix = "O banco de dados do MARKYS PDV está corrompido"

// fatalStartup registra a mensagem em português (log + marcador para a
// janela) e encerra. O detalhe técnico vai antes, em log.Printf comum.
func fatalStartup(format string, args ...any) {
	log.Printf("%s%s", fatalMarker, fmt.Sprintf(format, args...))
	os.Exit(1)
}

// extractFatalMessage devolve o texto depois do marcador na saída capturada
// do servidor, ou "" se não houver.
func extractFatalMessage(output string) string {
	idx := strings.LastIndex(output, fatalMarker)
	if idx < 0 {
		return ""
	}
	return strings.TrimSpace(output[idx+len(fatalMarker):])
}

func isLockedError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "locked") || strings.Contains(msg, "busy")
}

// inspectDatabase roda integrity_check num banco existente, sem escrever
// nele. Banco inexistente ou vazio (instalação nova) é considerado íntegro.
// corrupt=true só para dano de verdade; banco travado por outro processo
// volta como err, para não disparar preservação/restauração à toa.
func inspectDatabase(dbPath string) (corrupt bool, detail string, err error) {
	if dbPath == "" || dbPath == ":memory:" {
		return false, "", nil
	}
	info, statErr := os.Stat(dbPath)
	if errors.Is(statErr, os.ErrNotExist) {
		return false, "", nil
	}
	if statErr != nil {
		return false, "", statErr
	}
	if info.Size() == 0 {
		return false, "", nil // arquivo vazio = banco novo para o SQLite
	}
	db, openErr := sql.Open("sqlite", dbPath)
	if openErr != nil {
		return false, "", openErr
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, _ = db.Exec("PRAGMA busy_timeout=2000")
	rows, queryErr := db.Query("PRAGMA integrity_check(10)")
	if queryErr != nil {
		if isLockedError(queryErr) {
			return false, "", queryErr
		}
		return true, queryErr.Error(), nil
	}
	defer rows.Close()
	var results []string
	for rows.Next() {
		var line string
		if scanErr := rows.Scan(&line); scanErr != nil {
			return true, scanErr.Error(), nil
		}
		results = append(results, line)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		if isLockedError(rowsErr) {
			return false, "", rowsErr
		}
		return true, rowsErr.Error(), nil
	}
	if len(results) == 1 && results[0] == "ok" {
		return false, "", nil
	}
	if len(results) == 0 {
		return true, "integrity_check não devolveu resultado", nil
	}
	return true, strings.Join(results, "; "), nil
}

// preserveCorruptDatabase copia o banco corrompido (e -wal/-shm, se
// existirem) para arquivos datados ao lado do original. O original não é
// movido nem apagado. Devolve o caminho da cópia principal.
func preserveCorruptDatabase(dbPath string, now time.Time) (string, error) {
	// Tentativas repetidas de abrir não multiplicam cópias do mesmo banco:
	// cópia recente de mesmo tamanho já preserva o estado atual.
	if info, err := os.Stat(dbPath); err == nil {
		if existing, _ := filepath.Glob(dbPath + ".corrompido-*.db"); len(existing) > 0 {
			for _, path := range existing {
				if st, err := os.Stat(path); err == nil && st.Size() == info.Size() && now.Sub(st.ModTime()) < 24*time.Hour {
					log.Printf("cópia de preservação recente já existe: %s", path)
					return path, nil
				}
			}
		}
	}
	stamp := now.Format("20060102-150405")
	dest := fmt.Sprintf("%s.corrompido-%s.db", dbPath, stamp)
	for i := 2; ; i++ {
		if _, err := os.Stat(dest); errors.Is(err, os.ErrNotExist) {
			break
		}
		dest = fmt.Sprintf("%s.corrompido-%s-%d.db", dbPath, stamp, i)
	}
	if err := copyFileSync(dbPath, dest); err != nil {
		return "", err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(dbPath + suffix); err == nil {
			// Cópia do WAL/SHM é apoio para o suporte; falhar nela não
			// invalida a cópia principal já feita.
			if err := copyFileSync(dbPath+suffix, dest+suffix); err != nil {
				log.Printf("aviso: não foi possível copiar %s: %v", dbPath+suffix, err)
			}
		}
	}
	return dest, nil
}

func copyFileSync(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0640)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dest)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		_ = os.Remove(dest)
		return err
	}
	return out.Close()
}

// validBackupFile confere integridade e presença das tabelas centrais,
// no mesmo espírito da validação de restauração do admin.go.
func validBackupFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		return false
	}
	corrupt, _, err := inspectDatabase(path)
	if err != nil || corrupt {
		return false
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return false
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, table := range []string{"products", "users", "sales"} {
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&n); err != nil || n != 1 {
			return false
		}
	}
	return true
}

// findLatestValidBackup procura o backup automático válido mais recente na
// pasta backups ao lado do banco. A pasta configurada pelo usuário fica
// gravada dentro do próprio banco (ilegível quando ele corrompe), então o
// caminho padrão é o único localizável nesta situação. Backup corrompido é
// pulado em favor do anterior válido.
func findLatestValidBackup(dbDir string) (string, time.Time, bool) {
	folder := filepath.Join(dbDir, "backups")
	entries, err := os.ReadDir(folder)
	if err != nil {
		return "", time.Time{}, false
	}
	type candidate struct {
		path string
		mod  time.Time
	}
	var candidates []candidate
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".db") {
			continue
		}
		if !strings.HasPrefix(e.Name(), backupFilePrefix) && !strings.HasPrefix(e.Name(), "antes-restauracao-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		candidates = append(candidates, candidate{filepath.Join(folder, e.Name()), info.ModTime()})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].mod.Equal(candidates[j].mod) {
			return candidates[i].mod.After(candidates[j].mod)
		}
		return candidates[i].path > candidates[j].path
	})
	// Teto de tentativas: integrity_check em backup grande leva segundos;
	// se os 5 mais recentes estão ruins, o suporte decide o próximo passo.
	for i, c := range candidates {
		if i >= 5 {
			break
		}
		if validBackupFile(c.path) {
			return c.path, c.mod, true
		}
	}
	return "", time.Time{}, false
}

// restoreBackupOverDatabase coloca o backup no lugar do banco corrompido.
// O corrompido já foi copiado por preserveCorruptDatabase; aqui ele ainda é
// renomeado (nunca apagado), junto com -wal/-shm, para o WAL velho não ser
// aplicado por cima do banco restaurado. Se algo falhar no meio, tenta
// devolver os nomes originais.
func restoreBackupOverDatabase(backupPath, dbPath string, now time.Time) error {
	tmp := dbPath + ".restaurando"
	_ = os.Remove(tmp)
	if err := copyFileSync(backupPath, tmp); err != nil {
		return fmt.Errorf("não foi possível copiar o backup: %w", err)
	}
	if corrupt, detail, err := inspectDatabase(tmp); err != nil || corrupt {
		_ = os.Remove(tmp)
		return fmt.Errorf("o backup copiado não passou na conferência (%s)", detail)
	}
	stamp := now.Format("20060102-150405")
	type moved struct{ from, to string }
	var renames []moved
	rollback := func() {
		for i := len(renames) - 1; i >= 0; i-- {
			_ = os.Rename(renames[i].to, renames[i].from)
		}
		_ = os.Remove(tmp)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		from := dbPath + suffix
		if _, err := os.Stat(from); errors.Is(err, os.ErrNotExist) {
			continue
		}
		to := fmt.Sprintf("%s.corrompido-original-%s%s", dbPath, stamp, suffix)
		if err := os.Rename(from, to); err != nil {
			rollback()
			return fmt.Errorf("não foi possível preservar o arquivo atual %s: %w", filepath.Base(from), err)
		}
		renames = append(renames, moved{from, to})
	}
	if err := os.Rename(tmp, dbPath); err != nil {
		rollback()
		return fmt.Errorf("não foi possível colocar o backup no lugar: %w", err)
	}
	return nil
}

// handleCorruptDatabase é o caminho completo ao detectar corrupção:
// preserva cópia datada, procura backup válido e, somente se allowRestore
// (pedido explícito do usuário na tela de recuperação), restaura.
// Sem restauração, devolve a mensagem clara para mostrar ao usuário.
func handleCorruptDatabase(dbPath, detail string, allowRestore bool, now time.Time) (recovered bool, fatalMessage string) {
	log.Printf("banco corrompido detectado em %s: %s", dbPath, detail)
	preserved, err := preserveCorruptDatabase(dbPath, now)
	if err != nil {
		return false, fmt.Sprintf("%s e não foi possível fazer a cópia de preservação (%v). "+
			"Não apague a pasta de dados e fale com o suporte no WhatsApp %s antes de tentar de novo.",
			corruptMessagePrefix, err, supportWhatsApp)
	}
	log.Printf("cópia do banco corrompido preservada em %s", preserved)

	backupPath, backupMod, hasBackup := findLatestValidBackup(filepath.Dir(dbPath))

	if allowRestore && hasBackup {
		if err := restoreBackupOverDatabase(backupPath, dbPath, now); err != nil {
			log.Printf("restauração do backup %s falhou: %v", backupPath, err)
			return false, fmt.Sprintf("%s. A cópia preservada está em %s, mas a restauração do backup de %s falhou (%v). "+
				"Nada foi apagado. Fale com o suporte no WhatsApp %s.",
				corruptMessagePrefix, preserved, backupMod.Format("02/01/2006 às 15:04"), err, supportWhatsApp)
		}
		log.Printf("banco restaurado do backup %s (de %s); corrompido preservado em %s",
			backupPath, backupMod.Format("02/01/2006 15:04"), preserved)
		return true, ""
	}

	msg := fmt.Sprintf("%s. Seus dados NÃO foram apagados: o arquivo atual continua no lugar e uma cópia de preservação foi salva em %s. "+
		"Não apague a pasta de dados.", corruptMessagePrefix, preserved)
	if hasBackup {
		msg += fmt.Sprintf(" Há um backup automático válido de %s (%s). Para voltar a vender, restaure esse backup pela tela de recuperação ou fale com o suporte no WhatsApp %s. "+
			"Vendas feitas depois da data do backup não estarão nele.", backupMod.Format("02/01/2006 às 15:04"), backupPath, supportWhatsApp)
	} else {
		msg += fmt.Sprintf(" Não foi encontrado backup automático válido na pasta backups. Fale com o suporte no WhatsApp %s para recuperar os dados antes de usar o sistema.", supportWhatsApp)
	}
	if allowRestore && !hasBackup {
		msg += " A restauração foi pedida, mas não há backup válido para restaurar."
	}
	return false, msg
}

// listenMessage traduz erro de abertura da porta para português claro.
func listenMessage(addr string, err error) string {
	port := addr
	if _, p, splitErr := net.SplitHostPort(addr); splitErr == nil {
		port = p
	}
	if isAddrInUse(err) {
		return fmt.Sprintf("A porta %s já está em uso por outro programa (ou o MARKYS PDV já está aberto neste computador). "+
			"Feche o outro programa ou a outra janela do PDV e abra de novo. Se continuar, fale com o suporte no WhatsApp %s.",
			port, supportWhatsApp)
	}
	return fmt.Sprintf("Não foi possível abrir a porta %s do MARKYS PDV (%v). "+
		"Confira se o antivírus/firewall não está bloqueando o programa e tente de novo. Se continuar, fale com o suporte no WhatsApp %s.",
		port, err, supportWhatsApp)
}

func isAddrInUse(err error) bool {
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "address already in use") ||
		strings.Contains(msg, "only one usage of each socket address")
}

// portFromAddr extrai a porta numérica do endereço de escuta (para o
// anúncio mDNS acompanhar PDV_ADDR em vez de assumir 2222 sempre).
func portFromAddr(addr string, fallback int) int {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return fallback
	}
	var port int
	if _, err := fmt.Sscanf(p, "%d", &port); err != nil || port <= 0 || port > 65535 {
		return fallback
	}
	return port
}
