# Gerador de chave de ativação — MarKys PDV

Programa do vendedor (dan) para gerar a chave de ativação de cada cliente.
Ele só funciona com o arquivo da **chave privada**, que fica guardado fora
do repositório e nunca é enviado a ninguém.

## Como vender à distância

1. O cliente instala o MarKys PDV e usa **7 dias grátis**.
2. Na tela de ativação aparece o **código da máquina** dele
   (ex.: `MK-AB12-CD34-EF56`). Ele te manda esse código no WhatsApp.
3. Você gera a chave dele:

   ```
   gerador-chave -chave-privada chave-privada-licenca.txt -maquina MK-AB12-CD34-EF56 -cliente "Mercadinho do Zé"
   ```

4. O programa imprime a chave (começa com `MKPDV-`). Você manda essa chave
   pro cliente no WhatsApp.
5. Ele cola a chave na tela de ativação e o sistema libera **pra sempre**
   (compra única, sem mensalidade, sem precisar de internet).

A chave só funciona no computador daquele código. Se o cliente trocar de
computador, ele te manda o código novo e você gera outra chave.

## Código de suporte (criar/promover o master)

O primeiro acesso do cliente cria só o **gerente** da loja. Administrador
master só existe com código de suporte assinado por você, válido por até
24 horas e só na máquina daquele código:

```
gerador-chave -chave-privada chave-privada-licenca.txt -suporte -maquina MK-AB12-CD34-EF56
```

Imprime um código `MKSUP-...`. O cliente cola na tela de suporte
(`POST /api/auth/support-master` com código, nome e senha nova) e o master
é criado/promovido naquela instalação. O código é de uso único. Não existe
senha universal.

## Compilar

```
go build -o gerador-chave ./cmd/gerador-chave
```

## Cuidados

- **Nunca** suba o arquivo da chave privada pro GitHub nem mande pra
  cliente. Quem tiver a privada gera chaves de graça pra sempre.
- Guarde uma cópia da privada em lugar seguro (pendrive, cofre de senhas).
  Se perder, não dá pra gerar chaves novas para as instalações atuais.
