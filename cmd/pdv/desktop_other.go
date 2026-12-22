//go:build !windows

package main

import (
	"errors"
	"log"
)

func runDesktop() error {
	return errors.New("o aplicativo desktop MARKYS está disponível para Windows nesta versão")
}

// showFatalMessageBox: fora do Windows não há janela; a mensagem já foi
// registrada no log por quem chamou.
func showFatalMessageBox(title, message string) {
	log.Printf("%s: %s", title, message)
}
