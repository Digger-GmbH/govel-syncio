package syncio

import (
	"context"
	"strconv"
	"strings"
	"unicode"
)

// bestandLookup is one ffhead title search for a Frei Wild article number.
type bestandLookup struct {
	products []ShopifyProduct
	err      error
}

// bestandArticle splits a Frei Wild line SKU into the ffhead "Bestand" article
// and an optional size. Warehouse SKUs such as 31067-9999-1244-M are not articles.
func mappedSourceVariant(variantMap map[string]string, destVariantID int64) (int64, bool) {
	if destVariantID == 0 {
		return 0, false
	}
	srcVar, ok := variantMap[strconv.FormatInt(destVariantID, 10)]
	if !ok || srcVar == "" {
		return 0, false
	}
	srcID, err := strconv.ParseInt(srcVar, 10, 64)
	if err != nil || srcID == 0 {
		return 0, false
	}
	return srcID, true
}

func unmappedLineLabel(li ShopifyLineItem) string {
	sku := strings.TrimSpace(li.SKU)
	if li.VariantID == 0 {
		if sku != "" {
			return sku
		}
		return "0"
	}
	id := strconv.FormatInt(li.VariantID, 10)
	if sku == "" {
		return id
	}
	return sku + "/" + id
}

func bestandArticle(sku string) (article, size string, ok bool) {
	sku = strings.TrimSpace(sku)
	if sku == "" || strings.Count(sku, "-") > 1 {
		return "", "", false
	}
	article, size, hasSize := strings.Cut(sku, "-")
	if !hasSize {
		size = ""
	}
	if len(article) < 4 || len(article) > 6 || !digitsOnly(article) {
		return "", "", false
	}
	if size != "" && !sizeToken(size) {
		return "", "", false
	}
	return article, size, true
}

func digitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func sizeToken(s string) bool {
	if s == "" || len(s) > 5 {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func bestandTitle(title, article string) bool {
	title = strings.TrimSpace(title)
	prefix := "bestand " + article
	if len(title) < len(prefix) || !strings.EqualFold(title[:len(prefix)], prefix) {
		return false
	}
	if len(title) == len(prefix) {
		return true
	}
	switch title[len(prefix)] {
	case ' ', ',', '-':
		return true
	default:
		return false
	}
}

func canonicalSize(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	switch s {
	case "2XL":
		return "XXL"
	case "3XL":
		return "XXXL"
	default:
		return s
	}
}

func oneSizeTitle(title string) bool {
	switch strings.ToUpper(strings.TrimSpace(title)) {
	case "", "ONESIZE", "DEFAULT TITLE", "DEFAULT":
		return true
	default:
		return false
	}
}

func variantSize(v ShopifyVariant) string {
	if size := canonicalSize(v.Title); size != "" && !oneSizeTitle(v.Title) {
		return size
	}
	if size := canonicalSize(v.Option1); size != "" && !oneSizeTitle(v.Option1) {
		return size
	}
	sku := strings.TrimSpace(v.SKU)
	if i := strings.LastIndex(sku, "-"); i >= 0 {
		return canonicalSize(sku[i+1:])
	}
	return ""
}

// pickBestandVariant chooses the ffhead variant for one Frei Wild article.
// A sized line must match one variant. An unsized line uses the only variant,
// or the ONESIZE variant when the product has several.
func pickBestandVariant(products []ShopifyProduct, article, size string) (int64, bool) {
	var hits []ShopifyVariant
	want := canonicalSize(size)
	for _, p := range products {
		if !bestandTitle(p.Title, article) {
			continue
		}
		if want == "" {
			if len(p.Variants) == 1 && p.Variants[0].ID != 0 {
				hits = append(hits, p.Variants[0])
				continue
			}
			for _, v := range p.Variants {
				if v.ID != 0 && oneSizeTitle(v.Title) {
					hits = append(hits, v)
				}
			}
			continue
		}
		for _, v := range p.Variants {
			if v.ID != 0 && variantSize(v) == want {
				hits = append(hits, v)
			}
		}
	}
	if len(hits) != 1 {
		return 0, false
	}
	return hits[0].ID, true
}

func (e *Engine) bestandSourceVariant(ctx context.Context, sourceShopID, sku string, cache map[string]bestandLookup) (int64, bool, error) {
	article, size, ok := bestandArticle(sku)
	if !ok || e == nil || e.Shopify == nil {
		return 0, false, nil
	}
	got, seen := cache[article]
	if !seen {
		products, err := e.Shopify.ListProductsByTitle(ctx, sourceShopID, "Bestand "+article)
		got = bestandLookup{products: products, err: err}
		cache[article] = got
	}
	if got.err != nil {
		return 0, false, got.err
	}
	id, found := pickBestandVariant(got.products, article, size)
	return id, found, nil
}
