package main

import (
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
	Code          string  `json:"code"`
	Name          string  `json:"name"`
	Unit          string  `json:"unit"`
	Price         float64 `json:"price"`
	Cost          float64 `json:"cost"`
	Barcode       string  `json:"barcode"`
	Category      string  `json:"category"`
	NCM           string  `json:"ncm"`
	CEST          string  `json:"cest"`
	CFOP          string  `json:"cfop"`
	TaxOrigin     string  `json:"tax_origin"`
	ImageURL      string  `json:"image_url"`
	Quantity      float64 `json:"quantity"`
	IsNFe         bool    `json:"is_nfe"`
	Duplicate     bool    `json:"duplicate"`
	ExistingStock float64 `json:"existing_stock,omitempty"`
	ExistingPrice float64 `json:"existing_price,omitempty"`
}

type xmlCatalogNode struct {
	XMLName  xml.Name
	Text     string           `xml:",chardata"`
	Children []xmlCatalogNode `xml:",any"`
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
	if len(raw) > 5<<20 {
		return nil, errors.New("O XML excede o limite de 5 MB.")
	}
	var root xmlCatalogNode
	dec := xml.NewDecoder(strings.NewReader(string(raw)))
	dec.Strict = true
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("XML inválido: %w", err)
	}
	var out []xmlCatalogItem
	seen := map[string]bool{}
	var walk func(xmlCatalogNode)
	walk = func(n xmlCatalogNode) {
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
	if len(out) > 5000 {
		return nil, errors.New("O XML contém mais de 5.000 produtos por arquivo.")
	}
	return out, nil
}

func (a *App) xmlImportPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Método não permitido", 405)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 5<<20)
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
	for i := range items {
		var stock float64
		var priceCents int64
		var qerr error
		if items[i].Barcode != "" {
			qerr = a.db.QueryRow("SELECT stock,price_cents FROM products WHERE barcode=? AND barcode<>''", items[i].Barcode).Scan(&stock, &priceCents)
		} else if items[i].Code != "" {
			qerr = a.db.QueryRow("SELECT stock,price_cents FROM products WHERE code=?", items[i].Code).Scan(&stock, &priceCents)
		} else {
			qerr = a.db.QueryRow("SELECT stock,price_cents FROM products WHERE name=? COLLATE NOCASE", items[i].Name).Scan(&stock, &priceCents)
		}
		if qerr == nil {
			items[i].Duplicate = true
			items[i].ExistingStock = stock
			items[i].ExistingPrice = float64(priceCents) / 100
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
		if p.Barcode != "" {
			err = tx.QueryRow("SELECT id FROM products WHERE barcode=? AND barcode<>''", p.Barcode).Scan(&existingID)
		} else if p.Code != "" {
			err = tx.QueryRow("SELECT id FROM products WHERE code=?", p.Code).Scan(&existingID)
		} else {
			err = tx.QueryRow("SELECT id FROM products WHERE name=? COLLATE NOCASE", p.Name).Scan(&existingID)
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
			if _, err = tx.Exec("UPDATE products SET stock=stock+?, cost_cents=CASE WHEN ?>0 THEN ? ELSE cost_cents END, updated_at=CURRENT_TIMESTAMP WHERE id=?", p.Quantity, int64(math.Round(p.Cost*100)), int64(math.Round(p.Cost*100)), existingID); err != nil {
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
