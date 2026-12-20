// Gerador de chaves de ativação do MarKys PDV (uso do vendedor).
//
// Sem o arquivo da chave privada este programa não gera nada. A chave
// privada NUNCA deve entrar no repositório nem ser enviada a clientes.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"example.com/markys-pdv/internal/licenca"
)

func main() {
	privadaPath := flag.String("chave-privada", "", "caminho do arquivo da chave privada (obrigatório)")
	maquina := flag.String("maquina", "", "código da máquina do cliente, ex.: MK-XXXX-XXXX-XXXX (obrigatório)")
	cliente := flag.String("cliente", "", "nome do cliente (obrigatório)")
	flag.Parse()

	if *privadaPath == "" || *maquina == "" || strings.TrimSpace(*cliente) == "" {
		fmt.Fprintln(os.Stderr, "Uso: gerador-chave -chave-privada <arquivo> -maquina MK-XXXX-XXXX-XXXX -cliente \"Nome do Cliente\"")
		os.Exit(2)
	}
	conteudo, err := os.ReadFile(*privadaPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Não foi possível ler o arquivo da chave privada:", err)
		os.Exit(1)
	}
	privada, err := licenca.PrivadaDoArquivo(string(conteudo))
	if err != nil {
		fmt.Fprintln(os.Stderr, "Chave privada inválida:", err)
		os.Exit(1)
	}
	chave, err := licenca.GerarChave(privada, licenca.Payload{
		CodigoMaquina: *maquina,
		Cliente:       strings.TrimSpace(*cliente),
		Tipo:          "completa",
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "Não foi possível gerar a chave:", err)
		os.Exit(1)
	}
	fmt.Println(chave)
}
