package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const nfeExemplo = `<?xml version="1.0" encoding="UTF-8"?>
<nfeProc xmlns="http://www.portalfiscal.inf.br/nfe"><NFe><infNFe>
<det nItem="1"><prod><cProd>7891001</cProd><cEAN>7891000100103</cEAN><xProd>ARROZ TIPO 1 5KG</xProd><NCM>10063021</NCM><CFOP>5102</CFOP><uCom>UN</uCom><qCom>10.0000</qCom><vUnCom>18.5000000000</vUnCom><vProd>185.00</vProd><cEANTrib>7891000100103</cEANTrib></prod></det>
<det nItem="2"><prod><cProd>7891002</cProd><cEAN>SEM GTIN</cEAN><xProd>FEIJAO CARIOCA 1KG</xProd><NCM>07133329</NCM><CFOP>5102</CFOP><uCom>UN</uCom><qCom>24.0000</qCom><vUnCom>6.2500000000</vUnCom><vProd>150.00</vProd></prod></det>
<det nItem="3"><prod><cProd>COCA2L</cProd><cEAN>7894900011517</cEAN><xProd>COCA COLA 2L</xProd><NCM>22021000</NCM><CFOP>5405</CFOP><uCom>UN</uCom><qCom>12.0000</qCom><vUnCom>7.9000000000</vUnCom><vProd>94.80</vProd></prod></det>
</infNFe></NFe></nfeProc>`

// NF-e: vUnCom é custo de compra (nunca preço de venda), qCom vira estoque,
// "SEM GTIN" vira barcode vazio.
func TestParseNFeCustoQuantidadeBarcode(t *testing.T) {
	items, err := parseXMLCatalog([]byte(nfeExemplo))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("esperava 3 itens, veio %d", len(items))
	}
	arroz := items[0]
	if !arroz.IsNFe || arroz.Cost != 18.50 || arroz.Price != 0 || arroz.Quantity != 10 || arroz.Barcode != "7891000100103" || arroz.NCM != "10063021" {
		t.Fatalf("arroz errado: %+v", arroz)
	}
	if items[1].Barcode != "" || items[1].Cost != 6.25 || items[1].Quantity != 24 {
		t.Fatalf("feijão errado: %+v", items[1])
	}
}

// Importar: novo entra com estoque da nota e preço confirmado; duplicado
// soma estoque e atualiza custo mantendo o preço de venda.
func TestXMLImportApplyNovoEDuplicado(t *testing.T) {
	app := newRodada3TestApp(t)
	if _, err := app.db.Exec("INSERT INTO products(code,name,unit,price_cents,cost_cents,barcode,stock,active) VALUES('COCA2L','Coca 2L','UN',1099,700,'7894900011517',5,1)"); err != nil {
		t.Fatal(err)
	}
	token := mobileSession(t, app, "gerente-xml", "manager", false)
	body := `{"update_duplicates":true,"items":[
		{"code":"7891001","name":"ARROZ TIPO 1 5KG","unit":"UN","price":25.90,"cost":18.50,"barcode":"7891000100103","ncm":"10063021","quantity":10,"is_nfe":true},
		{"code":"COCA2L","name":"COCA COLA 2L","unit":"UN","price":0,"cost":7.90,"barcode":"7894900011517","quantity":12,"is_nfe":true}
	]}`
	mux := http.NewServeMux()
	mux.HandleFunc("/api/products/import-xml/apply", app.xmlImportApply)
	req := httptest.NewRequest("POST", "/api/products/import-xml/apply", strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "markys_session", Value: token})
	rec := httptest.NewRecorder()
	app.authMiddleware(mux).ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("apply %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"imported":1`) || !strings.Contains(rec.Body.String(), `"updated":1`) {
		t.Fatalf("resposta inesperada: %s", rec.Body.String())
	}
	var stock float64
	var price, cost int64
	if err := app.db.QueryRow("SELECT stock,price_cents,cost_cents FROM products WHERE code='7891001'").Scan(&stock, &price, &cost); err != nil {
		t.Fatal(err)
	}
	if stock != 10 || price != 2590 || cost != 1850 {
		t.Fatalf("novo errado: estoque %v venda %d custo %d", stock, price, cost)
	}
	if err := app.db.QueryRow("SELECT stock,price_cents,cost_cents FROM products WHERE code='COCA2L'").Scan(&stock, &price, &cost); err != nil {
		t.Fatal(err)
	}
	if stock != 17 || price != 1099 || cost != 790 {
		t.Fatalf("duplicado errado: estoque %v venda %d custo %d (venda devia manter 1099)", stock, price, cost)
	}
}

// Planilha do Excel (SpreadsheetML) — formato do arquivo real do dan:
// cabeçalho mapeia colunas, preço é VENDA, quantidade é estoque inicial.
func TestParseSpreadsheetMLExcel(t *testing.T) {
	raw := []byte(`<?xml version="1.0"?><?mso-application progid="Excel.Sheet"?>
<Workbook xmlns="urn:schemas-microsoft-com:office:spreadsheet" xmlns:ss="urn:schemas-microsoft-com:office:spreadsheet">
<Worksheet ss:Name="Produtos"><Table>
<Row><Cell><Data ss:Type="String">Código interno / SKU</Data></Cell><Cell><Data ss:Type="String">Nome do produto</Data></Cell><Cell><Data ss:Type="String">Categoria</Data></Cell><Cell><Data ss:Type="String">Unidade de venda</Data></Cell><Cell><Data ss:Type="String">Preço de venda (R$)</Data></Cell><Cell><Data ss:Type="String">Quantidade inicial</Data></Cell></Row>
<Row><Cell><Data ss:Type="Number">1</Data></Cell><Cell><Data ss:Type="String">Arroz Branco Tipo 1 (5kg)</Data></Cell><Cell><Data ss:Type="String">Mercearia</Data></Cell><Cell><Data ss:Type="String">PCT</Data></Cell><Cell><Data ss:Type="Number">26.9</Data></Cell><Cell><Data ss:Type="Number">50</Data></Cell></Row>
<Row><Cell><Data ss:Type="Number">2</Data></Cell><Cell><Data ss:Type="String">Feijão Carioca (1kg)</Data></Cell><Cell><Data ss:Type="String">Mercearia</Data></Cell><Cell><Data ss:Type="String">PCT</Data></Cell><Cell><Data ss:Type="Number">7.5</Data></Cell><Cell><Data ss:Type="Number">60</Data></Cell></Row>
</Table></Worksheet></Workbook>`)
	items, err := parseXMLCatalog(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("esperava 2 itens, veio %d", len(items))
	}
	arroz := items[0]
	if arroz.Code != "1" || arroz.Name != "Arroz Branco Tipo 1 (5kg)" || arroz.Category != "Mercearia" || arroz.Unit != "PCT" || arroz.Price != 26.90 || arroz.Quantity != 50 || arroz.IsNFe {
		t.Fatalf("arroz errado: %+v", arroz)
	}
}

// Erro inesperado numa rota vira 500 e NÃO derruba o servidor.
func TestHeadersRecoverNaoFechaSistema(t *testing.T) {
	h := headers(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic("boom") }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/products/import-xml/preview", nil))
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "continua aberto") {
		t.Fatalf("esperava 500 tratado, veio %d: %s", rec.Code, rec.Body.String())
	}
}

// Código igual com nome diferente = conflito (nunca duplicado): prévia
// sugere código novo e apply sem resolver pula sem somar estoque errado;
// com código sugerido importa como novo; mesmo arquivo de novo = duplicado.
func TestXMLImportConflitoCodigoNomeDiferente(t *testing.T) {
	app := newRodada3TestApp(t)
	if _, err := app.db.Exec("INSERT INTO products(code,name,unit,price_cents,cost_cents,barcode,stock,active) VALUES('1','Arroz Branco Tipo 1 (5kg)','PCT',2690,0,'',50,1)"); err != nil {
		t.Fatal(err)
	}
	// Prévia: eletrônica SKU 1 com nome diferente
	rec := httptest.NewRecorder()
	app.xmlImportPreview(rec, httptest.NewRequest("POST", "/api/products/import-xml/preview", strings.NewReader(planilhaEletronica)))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"conflict":true`) || !strings.Contains(rec.Body.String(), `"suggested_code":"1-2"`) || strings.Contains(rec.Body.String(), `"duplicate":true`) {
		t.Fatalf("prévia conflito errada %d: %s", rec.Code, rec.Body.String())
	}
	token := mobileSession(t, app, "gerente-conflito", "manager", false)
	apply := func(body string) string {
		mux := http.NewServeMux()
		mux.HandleFunc("/api/products/import-xml/apply", app.xmlImportApply)
		req := httptest.NewRequest("POST", "/api/products/import-xml/apply", strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "markys_session", Value: token})
		r := httptest.NewRecorder()
		app.authMiddleware(mux).ServeHTTP(r, req)
		if r.Code != 200 {
			t.Fatalf("apply %d: %s", r.Code, r.Body.String())
		}
		return r.Body.String()
	}
	// Sem resolver (código 1, nome diferente): pula, estoque do arroz intacto
	out := apply(`{"update_duplicates":true,"items":[{"code":"1","name":"Resistor 10k","unit":"PCT","price":12.90,"quantity":40}]}`)
	if !strings.Contains(out, `"skipped":1`) {
		t.Fatalf("conflito sem resolver devia pular: %s", out)
	}
	var stock float64
	_ = app.db.QueryRow("SELECT stock FROM products WHERE code='1'").Scan(&stock)
	if stock != 50 {
		t.Fatalf("estoque errado somado: %v", stock)
	}
	// Com código sugerido: importa como novo
	out = apply(`{"update_duplicates":true,"items":[{"code":"1-2","name":"Resistor 10k","unit":"PCT","price":12.90,"quantity":40}]}`)
	if !strings.Contains(out, `"imported":1`) {
		t.Fatalf("com código novo devia importar: %s", out)
	}
	// Reimportar mesmo item: duplicado soma
	out = apply(`{"update_duplicates":true,"items":[{"code":"1-2","name":"Resistor 10k","unit":"PCT","price":12.90,"quantity":10}]}`)
	if !strings.Contains(out, `"updated":1`) {
		t.Fatalf("reimport devia somar: %s", out)
	}
	_ = app.db.QueryRow("SELECT stock FROM products WHERE code='1-2'").Scan(&stock)
	if stock != 50 {
		t.Fatalf("estoque duplicado errado: %v", stock)
	}
}

const planilhaEletronica = `<?xml version="1.0"?><?mso-application progid="Excel.Sheet"?>
<Workbook xmlns="urn:schemas-microsoft-com:office:spreadsheet" xmlns:ss="urn:schemas-microsoft-com:office:spreadsheet">
<Worksheet ss:Name="Produtos"><Table>
<Row><Cell><Data ss:Type="String">Código interno / SKU</Data></Cell><Cell><Data ss:Type="String">Nome do produto</Data></Cell><Cell><Data ss:Type="String">Categoria</Data></Cell><Cell><Data ss:Type="String">Unidade de venda</Data></Cell><Cell><Data ss:Type="String">Preço de venda (R$)</Data></Cell><Cell><Data ss:Type="String">Quantidade inicial</Data></Cell></Row>
<Row><Cell><Data ss:Type="Number">1</Data></Cell><Cell><Data ss:Type="String">Resistor 10k</Data></Cell><Cell><Data ss:Type="String">Componentes</Data></Cell><Cell><Data ss:Type="String">PCT</Data></Cell><Cell><Data ss:Type="Number">12.9</Data></Cell><Cell><Data ss:Type="Number">40</Data></Cell></Row>
</Table></Worksheet></Workbook>`

// Banco vazio (0 produtos): importar planilha sem código de barras NÃO pode
// gerar conflito — item sem barcode tem que consultar pelo código e, não
// achando nada, entrar como Novo. (Bug: qerr nil pulava a consulta e o item
// caía como "código já usado por outro produto" sugerindo código-2.)
func TestXMLImportPreviewBancoVazioSemConflito(t *testing.T) {
	app := newRodada3TestApp(t)
	rec := httptest.NewRecorder()
	app.xmlImportPreview(rec, httptest.NewRequest("POST", "/api/products/import-xml/preview", strings.NewReader(planilhaEletronica)))
	if rec.Code != 200 {
		t.Fatalf("prévia %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"conflict":true`) || strings.Contains(rec.Body.String(), `"duplicate":true`) || strings.Contains(rec.Body.String(), "suggested_code") {
		t.Fatalf("banco vazio gerou conflito/duplicado falso: %s", rec.Body.String())
	}
}

// Banco vazio + arquivo inteiro (códigos 1..30, sem barcode) e NF-e:
// nenhum conflito, nenhum duplicado — tudo Novo.
func TestXMLImportPreviewBancoVazioArquivoInteiroENFe(t *testing.T) {
	app := newRodada3TestApp(t)
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><?mso-application progid="Excel.Sheet"?><Workbook xmlns="urn:schemas-microsoft-com:office:spreadsheet" xmlns:ss="urn:schemas-microsoft-com:office:spreadsheet"><Worksheet ss:Name="Produtos"><Table>`)
	b.WriteString(`<Row><Cell><Data ss:Type="String">Código interno / SKU</Data></Cell><Cell><Data ss:Type="String">Nome do produto</Data></Cell><Cell><Data ss:Type="String">Preço de venda (R$)</Data></Cell><Cell><Data ss:Type="String">Quantidade inicial</Data></Cell></Row>`)
	for i := 1; i <= 30; i++ {
		b.WriteString(`<Row><Cell><Data ss:Type="Number">` + itoa(i) + `</Data></Cell><Cell><Data ss:Type="String">Produto ` + itoa(i) + `</Data></Cell><Cell><Data ss:Type="Number">9.9</Data></Cell><Cell><Data ss:Type="Number">5</Data></Cell></Row>`)
	}
	b.WriteString(`</Table></Worksheet></Workbook>`)
	for nome, raw := range map[string]string{"planilha30": b.String(), "nfe": nfeExemplo} {
		rec := httptest.NewRecorder()
		app.xmlImportPreview(rec, httptest.NewRequest("POST", "/api/products/import-xml/preview", strings.NewReader(raw)))
		body := rec.Body.String()
		if rec.Code != 200 || strings.Contains(body, `"conflict":true`) || strings.Contains(body, `"duplicate":true`) || strings.Contains(body, "suggested_code") {
			t.Fatalf("%s banco vazio com conflito falso %d: %s", nome, rec.Code, body)
		}
	}
}

// Repetido dentro do próprio arquivo: mesmo código+nome = file_duplicate;
// mesmo código nome diferente = conflito dizendo que é do arquivo.
func TestXMLImportPreviewRepetidoNoArquivo(t *testing.T) {
	app := newRodada3TestApp(t)
	raw := strings.Replace(planilhaEletronica, "</Table>",
		`<Row><Cell><Data ss:Type="Number">1</Data></Cell><Cell><Data ss:Type="String">Resistor 10k</Data></Cell><Cell><Data ss:Type="String">Componentes</Data></Cell><Cell><Data ss:Type="String">PCT</Data></Cell><Cell><Data ss:Type="Number">12.9</Data></Cell><Cell><Data ss:Type="Number">10</Data></Cell></Row>`+
			`<Row><Cell><Data ss:Type="Number">1</Data></Cell><Cell><Data ss:Type="String">Capacitor 1000uF</Data></Cell><Cell><Data ss:Type="String">Componentes</Data></Cell><Cell><Data ss:Type="String">UN</Data></Cell><Cell><Data ss:Type="Number">3.5</Data></Cell><Cell><Data ss:Type="Number">10</Data></Cell></Row></Table>`, 1)
	rec := httptest.NewRecorder()
	app.xmlImportPreview(rec, httptest.NewRequest("POST", "/api/products/import-xml/preview", strings.NewReader(raw)))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `"file_duplicate":true`) || !strings.Contains(body, "repetido no próprio arquivo") {
		t.Fatalf("repetido no arquivo mal tratado %d: %s", rec.Code, body)
	}
}

// Produto inativo com mesmo código+nome: duplicado sinalizado inativo
// (reativa ao importar), nunca conflito fantasma.
func TestXMLImportPreviewInativo(t *testing.T) {
	app := newRodada3TestApp(t)
	if _, err := app.db.Exec("INSERT INTO products(code,name,unit,price_cents,stock,active) VALUES('1','Resistor 10k','PCT',1290,7,0)"); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	app.xmlImportPreview(rec, httptest.NewRequest("POST", "/api/products/import-xml/preview", strings.NewReader(planilhaEletronica)))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `"duplicate":true`) || !strings.Contains(body, `"existing_inactive":true`) || strings.Contains(body, `"conflict":true`) {
		t.Fatalf("inativo mal tratado %d: %s", rec.Code, body)
	}
}

func itoa(i int) string {
	if i < 10 {
		return string(rune('0' + i))
	}
	return string(rune('0'+i/10)) + string(rune('0'+i%10))
}
