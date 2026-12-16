//go:build !windows

package main

import "errors"

func runDesktop() error {
	return errors.New("o aplicativo desktop MARKYS está disponível para Windows nesta versão")
}
