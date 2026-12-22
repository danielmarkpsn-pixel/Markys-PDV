package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

type xmlCatalogItem struct {
	Code             string  `json:"code"`
	Name             string  `json:"name"`
	Unit             string  `json:"unit"`
	Price            float64 `json:"price"`
	Cost             float64 `json:"cost"`
	Barcode          string  `json:"barcode"`
	Category         string  `json:"category"`
	NCM              string  `json:"ncm"`
	CEST             string  `json:"cest"`
	CFOP             string  `json:"cfop"`
	TaxOrigin        string  `json:"tax_origin"`
	ImageURL         string  `json:"image_url"`
	Quantity         float64 `json:"quantity"`
	IsNFe            bool    `json:"is_nfe"`
	Duplicate        bool    `json:"duplicate"`
	Conflict         bool    `json:"conflict,omitempty"`
	ConflictName     string  `json:"conflict_name,omitempty"`
	SuggestedCode    string  `json:"suggested_code,omitempty"`
	ExistingStock    float64 `json:"existing_stock,omitempty"`
	ExistingPrice    float64 `json:"existing_price,omitempty"`
	FileDuplicate    bool    `json:"file_duplicate,omitempty"`
	ExistingInactive bool    `json:"existing_inactive,omitempty"`
}

type xmlCatalogNode struct {
	XMLName  xml.Name
	Attrs    []xml.Attr
	Text     string
	Children []xmlCatalogNode
}

// Limites da importação de XML (auditoria item 13): arquivo malicioso
// dentro dos 5 MB não pode travar nem estourar a memória do caixa.
// Folga larga sobre o legítimo: NF-e tem ~8 níveis e, mesmo com imposto
// detalhado, ~55 elementos por item; planilha de supermercado/eletrônica
// tem poucas dezenas de colunas e o teto de produtos é 5.000.
const (
	maxXMLBytes         = 5 << 20
	maxXMLDepth         = 100
	maxXMLElements      = 300000
	maxXMLAttrs         = 200000
	maxXMLProducts      = 5000
	maxSpreadsheetRows  = 10000
	maxSpreadsheetCols  = 256
	maxSpreadsheetCells = 500000
)

// parseXMLTree monta a árvore de forma iterativa (sem recursão do
// encoding/xml) cortando profundidade, elementos e atributos com erro
// claro antes de alocar memória demais.
func parseXMLTree(raw []byte) (xmlCatalogNode, error) {
	type frame struct {
		name     xml.Name
		attrs    []xml.Attr
		text     *strings.Builder // ponteiro: frame é copiado ao crescer a pilha
		children []xmlCatalogNode
	}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Strict = true
	var stack []frame
	var root *xmlCatalogNode
	elements, attrs := 0, 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return xmlCatalogNode{}, fmt.Errorf("XML inválido: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if root != nil && len(stack) == 0 {
				return xmlCatalogNode{}, errors.New("XML inválido: o arquivo tem mais de um elemento raiz.")
			}
			if len(stack) >= maxXMLDepth {
				return xmlCatalogNode{}, fmt.Errorf("O XML é complexo demais (elementos aninhados além do limite de %d níveis). Envie o XML da NF-e do fornecedor ou a planilha exportada em XML, sem alterações.", maxXMLDepth)
			}
			elements++
			if elements > maxXMLElements {
				return xmlCatalogNode{}, fmt.Errorf("O XML tem elementos demais (limite de %d por arquivo). Divida o arquivo e importe em partes.", maxXMLElements)
			}
			attrs += len(t.Attr)
			if attrs > maxXMLAttrs {
				return xmlCatalogNode{}, fmt.Errorf("O XML tem atributos demais (limite de %d por arquivo). Divida o arquivo e importe em partes.", maxXMLAttrs)
			}
			stack = append(stack, frame{name: t.Name, attrs: t.Attr, text: &strings.Builder{}})
		case xml.EndElement:
			if len(stack) == 0 {
				return xmlCatalogNode{}, errors.New("XML inválido: fechamento de elemento sem abertura.")
			}
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			node := xmlCatalogNode{XMLName: f.name, Attrs: f.attrs, Text: f.text.String(), Children: f.children}
			if len(stack) == 0 {
				root = &node
			} else {
				parent := &stack[len(stack)-1]
				parent.children = append(parent.children, node)
			}
		case xml.CharData:
			if len(stack) == 0 {
				if strings.TrimSpace(string(t)) != "" {
					return xmlCatalogNode{}, errors.New("XML inválido: texto fora do elemento raiz.")
				}
			} else {
				stack[len(stack)-1].text.Write(t)
			}
		}
	}
	if root == nil {
		return xmlCatalogNode{}, errors.New("O arquivo não contém um XML válido. Envie o XML da NF-e do fornecedor ou a planilha exportada em XML.")
	}
	return *root, nil
}

func (n xmlCatalogNode) attr(local string) string {
	for _, a := range n.Attrs {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// stripAccents: "Código"/"Preço" -> "codigo"/"preco" pra mapear cabeçalho.
func stripAccents(s string) string {
	repl := map[rune]rune{'á': 'a', 'à': 'a', 'â': 'a', 'ã': 'a', 'é': 'e', 'ê': 'e', 'í': 'i', 'ó': 'o', 'ô': 'o', 'õ': 'o', 'ú': 'u', 'ç': 'c'}
	return strings.Map(func(r rune) rune {
		if v, ok := repl[unicode.ToLower(r)]; ok {
			return v
		}
		return unicode.ToLower(r)
	}, s)
}

// parseSpreadsheetML: XML de planilha do Excel (Workbook/Worksheet/Table/
// Row/Cell/Data), formato do arquivo real do dan. A primeira linha é o
// cabeçalho e mapeia as colunas; preço aqui é VENDA e quantidade é o
// estoque inicial. Retorna nil, nil se não for planilha; erro claro se
// for planilha fora dos limites (ss:Index gigante, linhas/células demais).
func parseSpreadsheetML(root xmlCatalogNode) ([]xmlCatalogItem, error) {
	var rows [][]string
	var walkErr error
	rowCount, cellCount := 0, 0
	var walk func(xmlCatalogNode)
	walk = func(n xmlCatalogNode) {
		if walkErr != nil {
			return
		}
		if n.XMLName.Local == "Row" {
			rowCount++
			if rowCount > maxSpreadsheetRows {
				walkErr = fmt.Errorf("A planilha tem linhas demais (limite de %d linhas por arquivo). Divida o arquivo e importe em partes.", maxSpreadsheetRows)
				return
			}
			var cells []string
			for _, c := range n.Children {
				if c.XMLName.Local != "Cell" {
					continue
				}
				cellCount++
				if cellCount > maxSpreadsheetCells {
					walkErr = fmt.Errorf("A planilha tem células demais (limite de %d células por arquivo). Divida o arquivo e importe em partes.", maxSpreadsheetCells)
					return
				}
				// ss:Index pula colunas vazias (célula esparsa). Índice
				// fora do limite NÃO vira alocação: erro claro na hora.
				if rawIdx := strings.TrimSpace(c.attr("Index")); rawIdx != "" {
					idx, err := strconv.Atoi(rawIdx)
					if err != nil || idx < 1 || idx > maxSpreadsheetCols {
						walkErr = fmt.Errorf("A planilha tem uma célula em coluna inválida (ss:Index=%q; limite de %d colunas). Exporte a planilha de novo pelo Excel e tente outra vez.", rawIdx, maxSpreadsheetCols)
						return
					}
					for len(cells) < idx-1 {
						cells = append(cells, "")
					}
				}
				if len(cells) >= maxSpreadsheetCols {
					walkErr = fmt.Errorf("A planilha tem colunas demais (limite de %d colunas por arquivo). Deixe só as colunas de código, nome, preço e quantidade e importe de novo.", maxSpreadsheetCols)
					return
				}
				val := ""
				for _, d := range c.Children {
					if d.XMLName.Local == "Data" {
						val = strings.TrimSpace(d.Text)
					}
				}
				cells = append(cells, val)
			}
			if len(cells) > 0 {
				rows = append(rows, cells)
			}
			return
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
	if walkErr != nil {
		return nil, walkErr
	}
	if len(rows) < 2 {
		return nil, nil
	}
	col := map[string]int{}
	for i, h := range rows[0] {
		h = stripAccents(h)
		switch {
		case strings.Contains(h, "barra") || strings.Contains(h, "ean") || strings.Contains(h, "gtin"):
			col["barcode"] = i
		case strings.Contains(h, "sku") || strings.Contains(h, "codigo"):
			col["code"] = i
		case strings.Contains(h, "nome") || strings.Contains(h, "produto") || strings.Contains(h, "descricao"):
			col["name"] = i
		case strings.Contains(h, "categoria") || strings.Contains(h, "grupo"):
			col["category"] = i
		case strings.Contains(h, "unidade"):
			col["unit"] = i
		case strings.Contains(h, "custo"):
			col["cost"] = i
		case strings.Contains(h, "preco") || strings.Contains(h, "valor"):
			col["price"] = i
		case strings.Contains(h, "quantidade") || strings.Contains(h, "estoque"):
			col["quantity"] = i
		}
	}
	nameIdx, hasName := col["name"]
	priceIdx, hasPrice := col["price"]
	if !hasName || !hasPrice {
		return nil, nil
	}
	get := func(row []string, key string) string {
		if i, ok := col[key]; ok && i < len(row) {
			return strings.TrimSpace(row[i])
		}
		return ""
	}
	var out []xmlCatalogItem
	for _, row := range rows[1:] {
		if nameIdx >= len(row) || priceIdx >= len(row) {
			continue
		}
		name := strings.TrimSpace(row[nameIdx])
		price, ok := xmlNumber(row[priceIdx])
		if name == "" || !ok {
			continue
		}
		code := get(row, "code")
		if strings.HasSuffix(code, ".0") { // SKU numérico do Excel: 1.0 -> 1
			code = strings.TrimSuffix(code, ".0")
		}
		cost, _ := xmlNumber(get(row, "cost"))
		qty, _ := xmlNumber(get(row, "quantity"))
		unit := get(row, "unit")
		if unit == "" {
			unit = "UN"
		}
		out = append(out, xmlCatalogItem{
			Code: code, Name: name, Unit: unit,
			Price: math.Round(price*100) / 100, Cost: math.Round(cost*100) / 100,
			Barcode: get(row, "barcode"), Category: get(row, "category"),
			Quantity: qty, IsNFe: false,
		})
		if len(out) > maxXMLProducts {
			return nil, errors.New("A planilha contém mais de 5.000 produtos por arquivo.")
		}
	}
	return out, nil
}

func normalizeXMLKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
func xmlChildValues(n xmlCatalogNode) map[string]string {
	m := map[string]string{}
	for _, c := range n.Children {
		key := normalizeXMLKey(c.XMLName.Local)
		if key != "" {
			m[key] = strings.TrimSpace(c.Text)
		}
	}
	return m
}
func firstXMLValue(m map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(m[normalizeXMLKey(k)]); v != "" {
			return v
		}
	}
	return ""
}
func xmlNumber(raw string) (float64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	raw = strings.ReplaceAll(raw, "R$", "")
	raw = strings.ReplaceAll(raw, " ", "")
	if strings.Contains(raw, ",") {
		raw = strings.ReplaceAll(raw, ".", "")
		raw = strings.ReplaceAll(raw, ",", ".")
	}
	v, err := strconv.ParseFloat(raw, 64)
	return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}
func parseXMLCatalog(raw []byte) ([]xmlCatalogItem, error) {
	if len(raw) == 0 {
		return nil, errors.New("O arquivo XML está vazio.")
	}
	if len(raw) > maxXMLBytes {
		return nil, errors.New("O XML excede o limite de 5 MB.")
	}
	root, err := parseXMLTree(raw)
	if err != nil {
		return nil, err
	}
	// Planilha do Excel (SpreadsheetML) primeiro: cabeçalho mapeia colunas.
	sheet, err := parseSpreadsheetML(root)
	if err != nil {
		return nil, err
	}
	if len(sheet) > 0 {
		return sheet, nil
	}
	var out []xmlCatalogItem
	seen := map[string]bool{}
	var walk func(xmlCatalogNode)
	walk = func(n xmlCatalogNode) {
		if len(out) > maxXMLProducts {
			return // já estourou: para de andar, erro claro abaixo
		}
		m := xmlChildValues(n)
		name := firstXMLValue(m, "nome", "name", "xProd", "descricao_produto", "product_name", "produto_nome")
		vUnCom := firstXMLValue(m, "vUnCom")
		isNFe := firstXMLValue(m, "xProd") != "" && (vUnCom != "" || firstXMLValue(m, "vProd") != "")
		qty, _ := xmlNumber(firstXMLValue(m, "qCom", "quantidade", "estoque", "stock", "quantity"))
		var price, cost float64
		var priceOK bool
		if isNFe {
			if vUnCom != "" {
				cost, priceOK = xmlNumber(vUnCom) // NF-e: vUnCom é CUSTO de compra, nunca preço de venda
			} else if total, ok := xmlNumber(firstXMLValue(m, "vProd")); ok && qty > 0 {
				cost, priceOK = total/qty, true
			}
			price = 0
		} else {
			price, priceOK = xmlNumber(firstXMLValue(m, "preco_venda", "preco", "price", "valor_venda", "retail_price", "selling_price"))
			cost, _ = xmlNumber(firstXMLValue(m, "preco_custo", "custo", "cost", "valor_custo", "purchase_price"))
		}
		if name != "" && priceOK {
			barcode := firstXMLValue(m, "codigo_barras", "barcode", "ean", "gtin", "cEAN", "cEANTrib")
			if strings.EqualFold(barcode, "SEM GTIN") {
				barcode = ""
			}
			item := xmlCatalogItem{
				Code: firstXMLValue(m, "codigo", "code", "sku", "cProd", "codigo_interno"),
				Name: name, Unit: firstXMLValue(m, "unidade", "unit", "uCom", "un"),
				Price: math.Round(price*100) / 100, Cost: math.Round(cost*100) / 100,
				Barcode:  barcode,
				Category: firstXMLValue(m, "categoria", "category", "grupo", "category_name"),
				NCM:      firstXMLValue(m, "ncm"), CEST: firstXMLValue(m, "cest"), CFOP: firstXMLValue(m, "cfop"),
				TaxOrigin: firstXMLValue(m, "origem_tributaria", "tax_origin", "orig"),
				ImageURL:  firstXMLValue(m, "imagem_url", "image_url", "imagem", "image"),
				Quantity:  qty, IsNFe: isNFe,
			}
			key := strings.ToLower(item.Name) + "|" + item.Barcode + "|" + item.Code
			if !seen[key] {
				seen[key] = true
				out = append(out, item)
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
	if len(out) == 0 {
		return nil, errors.New("Não encontrei produtos nesse XML. Envie o XML da nota fiscal (NF-e) do fornecedor ou um catálogo com nome e preço de cada produto.")
	}
	if len(out) > maxXMLProducts {
		return nil, errors.New("O XML contém mais de 5.000 produtos por arquivo.")
	}
	return out, nil
}

// namesMatch: mesmo produto? Normaliza acento/caixa/pontuação; aceita
// nome abreviado ("Coca 2L" x "COCA COLA 2L"), recusa nome diferente.
func namesMatch(a, b string) bool {
	tok := func(s string) map[string]bool {
		m := map[string]bool{}
		for _, t := range strings.FieldsFunc(stripAccents(s), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}) {
			m[t] = true
		}
		return m
	}
	ta, tb := tok(a), tok(b)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	inter := 0
	for t := range ta {
		if tb[t] {
			inter++
		}
	}
	smaller := len(ta)
	if len(tb) < smaller {
		smaller = len(tb)
	}
	union := len(ta) + len(tb) - inter
	return inter == smaller || float64(inter)/float64(union) >= 0.6
}

func (a *App) xmlImportPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Método não permitido", 405)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxXMLBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Não foi possível ler o XML (limite de 5 MB).", 400)
		return
	}
	items, err := parseXMLCatalog(raw)
	if err != nil {
		http.Error(w, err.Error(), 422)
		return
	}
	usedCodes := map[string]bool{}
	for _, it := range items {
		if it.Code != "" {
			usedCodes[it.Code] = true
		}
	}
	suggest := func(base string) string {
		if base == "" {
			base = "XML"
		}
		for n := 2; ; n++ {
			cand := fmt.Sprintf("%s-%d", base, n)
			var cnt int
			_ = a.db.QueryRow("SELECT COUNT(*) FROM products WHERE code=?", cand).Scan(&cnt)
			if cnt == 0 && !usedCodes[cand] {
				usedCodes[cand] = true
				return cand
			}
		}
	}
	seenInFile := map[string]string{} // "code:X"/"barcode:X" -> nome da 1ª ocorrência
	for i := range items {
		// Repetido dentro do próprio arquivo: avisa claro, nunca confunde
		// com produto cadastrado.
		fileName := ""
		if items[i].Code != "" {
			fileName = seenInFile["code:"+items[i].Code]
		}
		if fileName == "" && items[i].Barcode != "" {
			fileName = seenInFile["barcode:"+items[i].Barcode]
		}
		if fileName != "" {
			if namesMatch(fileName, items[i].Name) {
				items[i].FileDuplicate = true
				items[i].ConflictName = fileName
			} else {
				items[i].Conflict = true
				items[i].ConflictName = fileName + " (repetido no próprio arquivo)"
				items[i].SuggestedCode = suggest(items[i].Code)
			}
			continue
		}
		if items[i].Code != "" {
			seenInFile["code:"+items[i].Code] = items[i].Name
		}
		if items[i].Barcode != "" {
			seenInFile["barcode:"+items[i].Barcode] = items[i].Name
		}
		// Consulta no banco: código de barras, depois código, depois nome
		// (só quando não há código nem barras). "found" explícito — erro
		// nil de consulta pulada NÃO é produto existente.
		var stock float64
		var priceCents int64
		var existingName string
		var active int
		found := false
		lookup := func(query, arg string) {
			if found {
				return
			}
			if err := a.db.QueryRow(query, arg).Scan(&existingName, &stock, &priceCents, &active); err == nil {
				found = true
			}
		}
		if items[i].Barcode != "" {
			lookup("SELECT name,stock,price_cents,active FROM products WHERE barcode=? AND barcode<>''", items[i].Barcode)
		}
		if items[i].Code != "" {
			lookup("SELECT name,stock,price_cents,active FROM products WHERE code=?", items[i].Code)
		}
		if items[i].Barcode == "" && items[i].Code == "" {
			lookup("SELECT name,stock,price_cents,active FROM products WHERE name=? COLLATE NOCASE", items[i].Name)
		}
		if !found {
			continue // Novo: banco vazio nunca gera conflito
		}
		items[i].ExistingInactive = active == 0
		if namesMatch(existingName, items[i].Name) {
			items[i].Duplicate = true
			items[i].ExistingStock = stock
			items[i].ExistingPrice = float64(priceCents) / 100
		} else {
			// Código/barras igual, nome diferente: conflito, nunca duplicado.
			items[i].Conflict = true
			items[i].ConflictName = existingName
			items[i].SuggestedCode = suggest(items[i].Code)
		}
	}
	jsonOut(w, 200, map[string]any{"source": "XML", "count": len(items), "items": items})
}
func (a *App) xmlImportApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Método não permitido", 405)
		return
	}
	user := a.currentUser(r)
	if user == nil || (user.Role != "admin" && user.Role != "manager") {
		http.Error(w, "Somente administrador ou gerente pode importar produtos.", 403)
		return
	}
	var body struct {
		Items            []xmlCatalogItem `json:"items"`
		UpdateDuplicates bool             `json:"update_duplicates"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&body); err != nil {
		http.Error(w, "Prévia XML inválida.", 400)
		return
	}
	if len(body.Items) == 0 || len(body.Items) > 1000 {
		http.Error(w, "Selecione entre 1 e 1.000 produtos por importação.", 400)
		return
	}
	tx, err := a.db.Begin()
	if err != nil {
		http.Error(w, "Não foi possível iniciar a importação.", 500)
		return
	}
	defer tx.Rollback()
	imported, updated, skipped := 0, 0, 0
	for _, p := range body.Items {
		p.Name = strings.TrimSpace(p.Name)
		p.Code = strings.TrimSpace(p.Code)
		p.Barcode = strings.TrimSpace(p.Barcode)
		p.Category = strings.TrimSpace(p.Category)
		p.Unit = strings.TrimSpace(p.Unit)
		if p.Name == "" || len(p.Name) > 200 || p.Price < 0 || p.Price > 1e9 || p.Cost < 0 || p.Cost > 1e9 || p.Quantity < 0 || p.Quantity > 1e7 {
			http.Error(w, "Produto com nome ou preço inválido; nenhum item foi gravado.", 400)
			return
		}
		var existingID int64
		var existingName string
		if p.Barcode != "" {
			err = tx.QueryRow("SELECT id,name FROM products WHERE barcode=? AND barcode<>''", p.Barcode).Scan(&existingID, &existingName)
		}
		if existingID == 0 && p.Code != "" {
			err = tx.QueryRow("SELECT id,name FROM products WHERE code=?", p.Code).Scan(&existingID, &existingName)
		}
		if existingID == 0 && p.Barcode == "" && p.Code == "" {
			err = tx.QueryRow("SELECT id,name FROM products WHERE name=? COLLATE NOCASE", p.Name).Scan(&existingID, &existingName)
		}
		if existingID > 0 && !namesMatch(existingName, p.Name) {
			// Conflito não resolvido: nunca somar estoque em outro produto.
			skipped++
			continue
		}
		if err != nil && err.Error() != "sql: no rows in result set" {
			http.Error(w, "Erro ao verificar produtos duplicados.", 500)
			return
		}
		if existingID > 0 {
			if !body.UpdateDuplicates {
				skipped++
				continue
			}
			// Entrada de mercadoria: soma estoque e atualiza custo, mantém preço de venda.
			if _, err = tx.Exec("UPDATE products SET active=1, stock=stock+?, cost_cents=CASE WHEN ?>0 THEN ? ELSE cost_cents END, updated_at=CURRENT_TIMESTAMP WHERE id=?", p.Quantity, int64(math.Round(p.Cost*100)), int64(math.Round(p.Cost*100)), existingID); err != nil {
				http.Error(w, "Não foi possível atualizar o estoque; a importação foi cancelada.", 500)
				return
			}
			if p.Quantity != 0 {
				if _, err = tx.Exec("INSERT INTO stock_movements(product_id,movement_type,quantity,reference_type,note) VALUES(?,'entry',?,'xml_import','Entrada pela importação de XML (nota do fornecedor)')", existingID, p.Quantity); err != nil {
					http.Error(w, "Não foi possível registrar a entrada de estoque.", 500)
					return
				}
			}
			updated++
			continue
		}
		code := p.Code
		if code == "" {
			code = fmt.Sprintf("XML-%06d", imported+1)
		}
		var count int
		if err = tx.QueryRow("SELECT COUNT(*) FROM products WHERE code=?", code).Scan(&count); err != nil {
			http.Error(w, "Erro ao validar código interno.", 500)
			return
		}
		if count > 0 {
			skipped++
			continue
		}
		if p.Unit == "" {
			p.Unit = "UN"
		}
		if len(p.Unit) > 10 {
			p.Unit = p.Unit[:10]
		}
		var categoryID int64
		if p.Category != "" {
			if len(p.Category) > 100 {
				p.Category = p.Category[:100]
			}
			err = tx.QueryRow("SELECT id FROM categories WHERE name=? COLLATE NOCASE", p.Category).Scan(&categoryID)
			if err != nil {
				res, e := tx.Exec("INSERT INTO categories(name) VALUES(?)", p.Category)
				if e != nil {
					http.Error(w, "Não foi possível criar categoria.", 500)
					return
				}
				categoryID, _ = res.LastInsertId()
			}
		}
		imageURL := strings.TrimSpace(p.ImageURL)
		if imageURL != "" {
			u, e := url.Parse(imageURL)
			if e != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
				imageURL = ""
			}
		}
		_, err = tx.Exec("INSERT INTO products(code,name,unit,price_cents,cost_cents,barcode,category_id,stock,ncm,cest,cfop,tax_origin,active,image_url) VALUES(?,?,?,?,?,?,NULLIF(?,0),?,?,?,?,?,1,?)",
			code, p.Name, p.Unit, int64(math.Round(p.Price*100)), int64(math.Round(p.Cost*100)), p.Barcode, categoryID, p.Quantity, p.NCM, p.CEST, p.CFOP, p.TaxOrigin, imageURL)
		if err != nil {
			http.Error(w, "Não foi possível gravar produto; a importação foi cancelada.", 409)
			return
		}
		if p.Quantity != 0 {
			var newID int64
			if err = tx.QueryRow("SELECT id FROM products WHERE code=?", code).Scan(&newID); err == nil {
				_, _ = tx.Exec("INSERT INTO stock_movements(product_id,movement_type,quantity,reference_type,note) VALUES(?,'entry',?,'xml_import','Estoque inicial pela importação de XML')", newID, p.Quantity)
			}
		}
		imported++
	}
	if _, err = tx.Exec("INSERT INTO audit_log(user_id,action,entity_type,entity_id,details) VALUES(?,?,?,?,?)", user.ID, "xml_catalog_import", "product", "", fmt.Sprintf("Importação XML: %d cadastrados, %d estoque atualizado, %d ignorados", imported, updated, skipped)); err != nil {
		http.Error(w, "Erro ao registrar auditoria; importação cancelada.", 500)
		return
	}
	if err = tx.Commit(); err != nil {
		http.Error(w, "Não foi possível confirmar a importação.", 500)
		return
	}
	jsonOut(w, 200, map[string]any{"imported": imported, "updated": updated, "skipped": skipped})
}
