# MARKYS PDV — Ponto de venda e gestão comercial local

O **MARKYS PDV** é um sistema de ponto de venda e gestão comercial local. A arquitetura utiliza um computador principal para executar o servidor e manter o banco de dados SQLite. Os demais dispositivos, quando utilizados pela rede local, acessam os serviços disponibilizados pelo computador principal.

> **Estado desta documentação:** descreve o código presente nesta branch de desenvolvimento. Os recursos de múltiplos caixas estão implementados em código, mas ainda dependem de compilação, testes funcionais e validação no ambiente real. Não considerar esta branch como versão liberada para instalação ou produção.

## Posicionamento comercial e uso recomendado

A oferta comercial do MARKYS PDV é destinada a **um computador principal por licença**. A comunicação comercial deve apresentar o produto para uso em um único computador do estabelecimento.

A possibilidade técnica de abrir o sistema em outros computadores pela rede local não altera, por si só, as condições comerciais da licença. A existência de recursos técnicos para identificar terminais e separar sessões de caixa nesta branch também não deve ser anunciada como benefício comercial garantido ou como operação multiestação homologada antes da validação e da definição das condições de licenciamento.

## Recursos do sistema

- Frente de caixa e registro de vendas.
- Cadastro e gerenciamento de produtos.
- Controle de estoque compartilhado no banco de dados do estabelecimento.
- Cadastro e consulta de clientes.
- Gerenciamento de usuários e permissões.
- Gerador de orçamentos.
- Persistência local com SQLite no computador principal.
- Acesso opcional por navegador em dispositivos da mesma rede local, sujeito às limitações deste documento.
- Nesta branch de desenvolvimento: estrutura de identificação de terminais e sessões de caixa independentes, ainda em validação.

## Arquitetura de execução

- **Computador principal:** executa o servidor HTTP e mantém o banco SQLite.
- **Banco central:** arquivo `data/markys-pdv.db`, armazenado no computador principal.
- **Dispositivos clientes:** acessam o servidor pela rede local; não mantêm bancos de dados independentes.
- **Dados compartilhados:** produtos, clientes e estoque permanecem no banco central.
- **Rede:** o servidor utiliza TCP na porta 2222 e descoberta local por mDNS/UDP 5353.

A disponibilidade do sistema nos dispositivos clientes depende de o computador principal permanecer ligado, com o servidor em execução e conectado à rede.

## Requisitos

- Computador principal com Windows 10/11 ou versão compatível.
- Navegador atualizado para acesso opcional pela rede local.
- Go 1.23 ou superior somente para executar ou compilar a partir do código-fonte.
- WebView2 Runtime para a aplicação desktop Wails no Windows.

## Acesso recomendado: computador principal

1. Extraia todos os arquivos do pacote para uma pasta permanente, por exemplo `C:\MARKYS-PDV`.
2. Conecte o computador ao roteador por cabo ou Wi-Fi.
3. Execute `INICIAR-MARKYS-PDV.bat`.
4. Na primeira execução, o Windows solicitará autorização de administrador para criar regras de Firewall para TCP 2222 e UDP 5353. Autorize somente se estiver em uma rede privada e confiável.
5. Na primeira execução, crie a conta de administrador.
6. Mantenha o servidor em execução enquanto o PDV estiver em uso.

O inicializador registra o servidor na inicialização do Windows para os próximos logins do mesmo usuário. Assim, depois de ligar o PC principal e entrar no Windows, o Markys PDV inicia automaticamente.

## Acesso opcional pela rede local

O acesso por outros computadores é uma capacidade técnica e deve ser testado na rede real antes de qualquer utilização operacional.

1. Conecte o dispositivo cliente à mesma rede Wi-Fi ou cabeada do servidor.
2. Abra Chrome, Edge ou outro navegador atualizado.
3. Acesse **http://markyspdv.local:2222**.
4. Entre com o usuário cadastrado no computador principal.

Não é necessário instalar o Markys PDV, editar o arquivo hosts ou executar scripts nos computadores clientes. O servidor anuncia o nome `markyspdv.local` por mDNS. Se a rede ou o Windows não resolver esse nome, use o IPv4 exibido no computador principal, seguido de `:2222`, por exemplo `http://192.168.0.10:2222`.

### Limitações do acesso em rede

- O desempenho depende do computador principal, da quantidade de dispositivos, do roteador, da qualidade da conexão e do tráfego simultâneo.
- Algumas redes Wi-Fi podem bloquear multicast ou isolamento entre clientes, impedindo a descoberta automática por mDNS.
- O servidor utiliza HTTP sem criptografia; mantenha o acesso restrito a uma rede local confiável.
- Não encaminhe a porta 2222 para a internet.
- A capacidade de acesso pela rede não equivale a uma garantia de operação multiestação.

## Controle de múltiplos caixas — implementação nesta branch

Esta seção documenta a implementação de desenvolvimento presente nesta branch. A validação funcional e operacional ainda está pendente.

### Objetivo da arquitetura

Permitir que diferentes terminais acessem o mesmo banco central, mantendo os dados gerais do estabelecimento compartilhados e separando as operações de cada caixa.

| Área | Comportamento implementado no código |
| --- | --- |
| Produtos e cadastro | Mantidos no banco central, compartilhados entre os terminais |
| Estoque | Utiliza a mesma base de dados; vendas registradas afetam o estoque comum |
| Clientes | Mantidos no banco central e acessíveis pelos terminais |
| Identificação do terminal | Chave persistente por perfil de navegador, enviada no cabeçalho `X-PDV-Terminal` |
| Nome do caixa | Registro automático com nomes sequenciais, como Caixa 01, Caixa 02 e Caixa 03 |
| Abertura | Cada terminal consulta e abre sua própria sessão de caixa |
| Vendas | A venda procura a sessão aberta correspondente ao terminal que fez a requisição |
| Fechamento | O fechamento é vinculado à sessão aberta daquele terminal |
| Relatório administrativo | Endpoint de relatório com filtro por terminal e consulta consolidada |
| Histórico anterior | A migração associa sessões antigas ao Caixa 01, sem apagar os registros |

### Como o terminal é identificado

- O navegador cria e mantém uma chave local chamada `markys_pdv_terminal_key`.
- As requisições para a API enviam essa identificação no cabeçalho `X-PDV-Terminal`.
- O servidor registra o terminal no banco central e atribui um nome sequencial.
- Abas do mesmo perfil de navegador compartilham a identificação; perfis de navegador diferentes são identificados separadamente.
- Se os dados locais do navegador forem apagados, uma nova identificação poderá ser criada e o navegador poderá ser reconhecido como outro terminal.

**Importante:** a identificação representa um perfil de navegador, não uma identificação física inviolável do computador. Não se deve apagar os dados locais do navegador que opera um caixa sem considerar esse efeito.

### Sessões e relatórios

Cada sessão de caixa possui vínculo com um terminal. O código separa a consulta de caixa aberto, a abertura e o fechamento por esse vínculo. Os pagamentos são totalizados por forma de pagamento: dinheiro, PIX, débito, crédito e vale.

O relatório administrativo disponibiliza consulta por terminal e consulta consolidada, agrupando as sessões e seus recebimentos. O acesso à rota administrativa é protegido pelo middleware de autenticação e pela restrição de perfil administrativo.

Rota da API implementada:

- `GET /api/admin/cash-report` — relatório de todos os terminais.
- `GET /api/admin/cash-report?terminal_id=1` — relatório filtrado pelo identificador do terminal.

### Migração e preservação dos dados

Na inicialização, a migração:

1. Verifica se a coluna `terminal_id` já existe em `cash_sessions`.
2. Adiciona a coluna quando necessário.
3. Cria o índice de consulta por terminal e situação da sessão.
4. Quando existem sessões antigas, registra o terminal legado como Caixa 01.
5. Associa as sessões antigas sem terminal ao Caixa 01.
6. Normaliza os códigos antigos vazios ou `PDV-01` para `Caixa 01`.

A implementação foi planejada para preservar o histórico existente. Ainda assim, é obrigatório fazer backup do banco antes de qualquer atualização e validar a migração em uma cópia dos dados antes de utilizar a versão em operação.

### Validações pendentes antes da liberação

A presença do código não significa que os cenários abaixo já foram aprovados. É necessário executar e registrar os testes:

- Compilação do projeto e execução dos testes automatizados.
- Abertura simultânea de três terminais e confirmação de identificadores distintos.
- Abertura de caixa independente em cada terminal.
- Registro de vendas em terminais diferentes e conferência do estoque compartilhado.
- Verificação de que uma venda fica vinculada ao caixa correto.
- Fechamento de um terminal sem fechar ou alterar as sessões dos demais.
- Conferência dos valores por forma de pagamento em cada caixa.
- Conferência do relatório individual e do consolidado para evitar duplicidades.
- Migração de uma cópia de banco com histórico anterior, verificando que os registros permanecem íntegros.
- Testes de concorrência, reinicialização do servidor e reconexão dos navegadores.

Até a conclusão dessas verificações, não instalar esta implementação em ambiente de operação nem considerá-la homologada para uso com vários caixas.

## Configuração técnica

| Variável | Padrão | Finalidade |
| --- | --- | --- |
| `PDV_ADDR` | `0.0.0.0:2222` | Escuta HTTP nas interfaces de rede do servidor |
| `PDV_DB` | `data/markys-pdv.db` | Caminho do banco SQLite no computador principal |

As regras do Firewall permitem TCP 2222 (PDV) e UDP 5353 (descoberta mDNS) somente no perfil Privado e na sub-rede local. Não encaminhe essa porta para a internet. Se a rede do Windows estiver como Pública, altere para Privada somente quando for uma rede confiável.

## Dados, segurança e backups

- O banco fica em `data/markys-pdv.db` na pasta do servidor.
- Os dispositivos conectados pela rede não mantêm cópias independentes do banco.
- Antes de atualizar, encerre o servidor e faça backup da pasta `data`.
- Proteja os backups, pois podem conter dados comerciais e pessoais.
- Não compartilhe o banco ou os backups publicamente.
- Mantenha o servidor e os dispositivos somente em rede confiável.

## Limites conhecidos

- O acesso por `markyspdv.local` depende de mDNS na rede e no dispositivo cliente.
- Redes Wi-Fi corporativas podem bloquear multicast ou comunicação entre clientes.
- O servidor usa HTTP sem criptografia e não deve ser exposto diretamente à internet.
- As sessões de login ficam em memória e são encerradas quando o servidor reinicia.
- O computador principal deve permanecer ligado para executar o sistema e manter os dados disponíveis.
- O sistema não emite NFC-e nem NF-e nesta versão.
- Os recursos de múltiplos caixas desta branch ainda não foram homologados por testes funcionais completos.

## Desenvolvimento

Para executar a partir do código-fonte:

```sh
go mod tidy
go run ./cmd/pdv
```

O workflow em `.github/workflows/build-windows.yml` executa os testes e gera o pacote Windows x64.

## Branches e liberação

A implementação de múltiplos caixas descrita neste documento está na branch:

`feature/caixa-premium-novo-cliente`

A atualização deste README e os commits dessa branch não representam publicação em produção. Não mesclar nem distribuir esta versão como release antes da conclusão das validações e da autorização de liberação.
