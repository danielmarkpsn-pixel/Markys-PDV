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
