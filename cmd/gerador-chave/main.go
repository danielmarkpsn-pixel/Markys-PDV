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
	"time"

	"example.com/markys-pdv/internal/licenca"
)

func main() {
	privadaPath := flag.String("chave-privada", "", "caminho do arquivo da chave privada (obrigatório)")
	maquina := flag.String("maquina", "", "código da máquina do cliente, ex.: MK-XXXX-XXXX-XXXX (obrigatório)")
	cliente := flag.String("cliente", "", "nome do cliente (obrigatório para chave de ativação)")
	suporte := flag.Bool("suporte", false, "gera código de suporte (MKSUP-) para criar/promover o administrador master, válido por até 24h")
	validadeHoras := flag.Int("validade-horas", 24, "validade do código de suporte em horas (1 a 24)")
	flag.Parse()

	if *privadaPath == "" || *maquina == "" || (!*suporte && strings.TrimSpace(*cliente) == "") {
		fmt.Fprintln(os.Stderr, "Uso (ativação): gerador-chave -chave-privada <arquivo> -maquina MK-XXXX-XXXX-XXXX -cliente \"Nome do Cliente\"")
		fmt.Fprintln(os.Stderr, "Uso (suporte):  gerador-chave -chave-privada <arquivo> -suporte -maquina MK-XXXX-XXXX-XXXX")
		os.Exit(2)
	}
	if *suporte && (*validadeHoras < 1 || *validadeHoras > 24) {
		fmt.Fprintln(os.Stderr, "-validade-horas deve ser de 1 a 24")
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
	if *suporte {
		codigo, err := licenca.GerarCodigoSuporte(privada, *maquina, time.Now().Add(time.Duration(*validadeHoras)*time.Hour))
		if err != nil {
			fmt.Fprintln(os.Stderr, "Não foi possível gerar o código de suporte:", err)
			os.Exit(1)
		}
		fmt.Println(codigo)
		return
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
