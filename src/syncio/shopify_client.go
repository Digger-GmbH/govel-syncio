package syncio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxListPages = 40

// HTTPStatusError is a non-2xx response from govel-shopify.
type HTTPStatusError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("govel-shopify %s %s: %s", e.Method, e.Path, readableBody(e.Status, e.Body))
}

// readableBody keeps an HTML document (Cloudflare's error page starts with
// "<!DOCTYPE html> <!--[if lt IE 7]>") out of job results and the status line.
func readableBody(status int, body string) string {
	msg := strings.TrimSpace(body)
	if msg == "" {
		if text := http.StatusText(status); text != "" {
			return text
		}
		return "empty response"
	}
	if htmlDocument(msg) {
		if status > 0 {
			return fmt.Sprintf("HTTP %d HTML page instead of JSON", status)
		}
		return "HTML page instead of JSON"
	}
	return msg
}

func htmlDocument(body string) bool {
	t := strings.ToLower(strings.TrimSpace(body))
	return strings.HasPrefix(t, "<!doctype") ||
		strings.HasPrefix(t, "<html") ||
		strings.Contains(t, "<!--[if lt ie 7]>")
}

// ReadableFailure is a failure string safe to show in the status line.
// An HTML document is replaced with one sentence.
func ReadableFailure(msg string) string {
	if htmlDocument(msg) {
		return "HTML page instead of JSON"
	}
	return strings.TrimSpace(msg)
}

func isTransientShopify(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var hs *HTTPStatusError
	if errors.As(err, &hs) {
		return hs.Status == 429 || hs.Status == 502 || hs.Status == 503 || hs.Status == 504
	}
	var ne net.Error
	return errors.As(err, &ne)
}

// Required Shopify use-cases (govel-shopify scopes catalog).
const (
	UseCaseInventoryWrite   = "catalog.inventory_write"  // write_inventory + read_inventory
	UseCaseProductWrite     = "catalog.product_write"    // write_products + read_products
	UseCaseOrdersWrite      = "orders.write"             // write_orders + read_orders
	UseCaseFulfillmentWrite = "orders.fulfillment_write" // merchant-managed FO write + read_orders
)

// ShopifyClient talks to govel-shopify HTTP API (not Shopify Admin directly).
// Write paths target govel-shopify#6 catalog APIs (docs/catalog-write.md).
type ShopifyClient struct {
	BaseURL      string
	HTTPClient   *http.Client
	MaxAttempts  int
	RetryBackoff []time.Duration
}

func NewShopifyClient(base string) *ShopifyClient {
	base = strings.TrimRight(base, "/")
	return &ShopifyClient{
		BaseURL: base,
		HTTPClient: &http.Client{
			Timeout: 180 * time.Second,
		},
	}
}

type ShopifyShop struct {
	ID         string   `json:"id"`
	ShopDomain string   `json:"shop_domain"`
	Name       string   `json:"name"`
	Enabled    bool     `json:"enabled"`
	APIVersion string   `json:"api_version"`
	Scopes     []string `json:"granted_scopes"`
}

// Product/variant views from govel-shopify encode with Go default (PascalCase) field names.
type ShopifyVariant struct {
	ID                int64  `json:"ID"`
	Title             string `json:"Title"`
	SKU               string `json:"SKU"`
	Barcode           string `json:"Barcode"`
	Price             string `json:"Price"`
	InventoryQuantity int32  `json:"InventoryQuantity"`
	InventoryItemID   int64  `json:"InventoryItemID"`
	Option1           string `json:"Option1"`
	Option2           string `json:"Option2"`
	Option3           string `json:"Option3"`
	UpdatedAt         string `json:"UpdatedAt"`
	UpdatedAtLower    string `json:"updated_at,omitempty"`
}

type ShopifyProduct struct {
	GovelShopID     string             `json:"GovelShopID"`
	ShopDomain      string             `json:"ShopDomain"`
	ID              int64              `json:"ID"`
	Title           string             `json:"Title"`
	Status          string             `json:"Status"`
	Vendor          string             `json:"Vendor"`
	ProductType     string             `json:"ProductType"`
	Tags            string             `json:"Tags"`
	BodyHTML        string             `json:"BodyHTML"`
	Variants        []ShopifyVariant   `json:"Variants"`
	Images          []ShopifyImage     `json:"Images"`
	ImagesLower     []ShopifyImage     `json:"images,omitempty"`
	Metafields      []ShopifyMetafield `json:"Metafields"`
	MetafieldsLower []ShopifyMetafield `json:"metafields,omitempty"`
}

type ShopifyImage struct {
	Src      string `json:"Src"`
	Alt      string `json:"Alt"`
	SrcLower string `json:"src,omitempty"`
	AltLower string `json:"alt,omitempty"`
}

func (im ShopifyImage) src() string {
	if im.Src != "" {
		return im.Src
	}
	return im.SrcLower
}

func (im ShopifyImage) alt() string {
	if im.Alt != "" {
		return im.Alt
	}
	return im.AltLower
}

type ShopifyMetafield struct {
	Namespace      string `json:"Namespace"`
	Key            string `json:"Key"`
	Value          string `json:"Value"`
	Type           string `json:"Type"`
	NamespaceLower string `json:"namespace,omitempty"`
	KeyLower       string `json:"key,omitempty"`
	ValueLower     string `json:"value,omitempty"`
	TypeLower      string `json:"type,omitempty"`
}

func (m ShopifyMetafield) namespace() string {
	if m.Namespace != "" {
		return m.Namespace
	}
	return m.NamespaceLower
}

func (m ShopifyMetafield) key() string {
	if m.Key != "" {
		return m.Key
	}
	return m.KeyLower
}

func (m ShopifyMetafield) value() string {
	if m.Value != "" {
		return m.Value
	}
	return m.ValueLower
}

func (m ShopifyMetafield) typ() string {
	if m.Type != "" {
		return m.Type
	}
	return m.TypeLower
}

func (p ShopifyProduct) allImages() []ShopifyImage {
	if len(p.Images) > 0 {
		return p.Images
	}
	return p.ImagesLower
}

func (p ShopifyProduct) allMetafields() []ShopifyMetafield {
	if len(p.Metafields) > 0 {
		return p.Metafields
	}
	return p.MetafieldsLower
}

type ShopCapability struct {
	UseCaseID      string   `json:"use_case_id"`
	Satisfied      bool     `json:"satisfied"`
	MissingScopes  []string `json:"missing_scopes"`
	GrantedUnknown bool     `json:"granted_unknown"`
}

type CreateProductInput struct {
	Title       string
	BodyHTML    string
	Vendor      string
	ProductType string
	Tags        string
	Status      string
	Variants    []CreateVariantInput
	Images      []map[string]any
	Metafields  []map[string]any
}

type CreateVariantInput struct {
	Title   string
	SKU     string
	Price   string
	Barcode string
	Option1 string
	Option2 string
	Option3 string
}

// Order/fulfillment views from govel-shopify encode with Go default (PascalCase) field names.
type ShopifyAddress struct {
	Name     string `json:"Name"`
	Company  string `json:"Company"`
	Address1 string `json:"Address1"`
	Address2 string `json:"Address2"`
	City     string `json:"City"`
	Province string `json:"Province"`
	Country  string `json:"Country"`
	Zip      string `json:"Zip"`
	Phone    string `json:"Phone"`
}

type ShopifyLineItem struct {
	ID              int64  `json:"ID"`
	Title           string `json:"Title"`
	SKU             string `json:"SKU"`
	Quantity        int32  `json:"Quantity"`
	CurrentQuantity *int32 `json:"CurrentQuantity"`
	Price           string `json:"Price"`
	ProductID       int64  `json:"ProductID"`
	VariantID       int64  `json:"VariantID"`
}

type ShopifyOrder struct {
	GovelShopID         string            `json:"GovelShopID"`
	ShopDomain          string            `json:"ShopDomain"`
	ID                  int64             `json:"ID"`
	Name                string            `json:"Name"`
	Email               string            `json:"Email"`
	FinancialStatus     string            `json:"FinancialStatus"`
	FulfillmentStatus   string            `json:"FulfillmentStatus"`
	Currency            string            `json:"Currency"`
	Note                string            `json:"Note"`
	Tags                string            `json:"Tags"`
	CreatedAt           string            `json:"CreatedAt"`
	ProcessedAt         string            `json:"ProcessedAt"`
	CancelledAt         string            `json:"CancelledAt"`
	CancelReason        string            `json:"CancelReason"`
	LineItems           []ShopifyLineItem `json:"LineItems"`
	ShippingAddress     *ShopifyAddress   `json:"ShippingAddress"`
	BillingAddress      *ShopifyAddress   `json:"BillingAddress"`
	NoteAttributes      []NoteAttribute   `json:"NoteAttributes"`
	NoteAttributesLower []NoteAttribute   `json:"note_attributes,omitempty"`
}

type ShopifyFulfillment struct {
	GovelShopID     string            `json:"GovelShopID"`
	ID              int64             `json:"ID"`
	OrderID         int64             `json:"OrderID"`
	Status          string            `json:"Status"`
	TrackingCompany string            `json:"TrackingCompany"`
	TrackingNumber  string            `json:"TrackingNumber"`
	TrackingURL     string            `json:"TrackingURL"`
	TrackingURLs    []string          `json:"TrackingURLs"`
	LineItems       []ShopifyLineItem `json:"LineItems"`
}

type CreateOrderInput struct {
	Email                  string
	FinancialStatus        string
	Note                   string
	Tags                   string
	InventoryBehaviour     string
	SendReceipt            bool
	SendFulfillmentReceipt bool
	LineItems              []CreateOrderLineItem
	ShippingAddress        *ShopifyAddress
	BillingAddress         *ShopifyAddress
	NoteAttributes         []NoteAttribute
}

type CreateOrderLineItem struct {
	VariantID int64
	Quantity  int32
	Title     string
	Price     string
	SKU       string
}

type NoteAttribute struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	NameP  string `json:"Name,omitempty"`
	ValueP string `json:"Value,omitempty"`
}

func (n NoteAttribute) name() string {
	if n.Name != "" {
		return n.Name
	}
	return n.NameP
}

func (n NoteAttribute) value() string {
	if n.Value != "" {
		return n.Value
	}
	return n.ValueP
}

func (o ShopifyOrder) noteAttributes() []NoteAttribute {
	if len(o.NoteAttributes) > 0 {
		return o.NoteAttributes
	}
	return o.NoteAttributesLower
}

type CreateFulfillmentInput struct {
	NotifyCustomer  bool
	TrackingCompany string
	TrackingNumber  string
	TrackingURL     string
}

func (c *ShopifyClient) attempts() int {
	if c.MaxAttempts > 0 {
		return c.MaxAttempts
	}
	return 3
}

func (c *ShopifyClient) backoff(attempt int) time.Duration {
	if len(c.RetryBackoff) == 0 {
		return time.Duration(attempt) * 200 * time.Millisecond
	}
	idx := attempt - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(c.RetryBackoff) {
		idx = len(c.RetryBackoff) - 1
	}
	return c.RetryBackoff[idx]
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *ShopifyClient) doJSON(ctx context.Context, method, path string, q url.Values, reqBody any, dest any) error {
	var body []byte
	if reqBody != nil {
		var err error
		body, err = json.Marshal(reqBody)
		if err != nil {
			return err
		}
	}
	attempts := c.attempts()
	var last error
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 {
			if err := sleepCtx(ctx, c.backoff(attempt-1)); err != nil {
				return err
			}
		}
		err := c.doJSONOnce(ctx, method, path, q, body, dest)
		if err == nil {
			return nil
		}
		last = err
		// Order create is not retried: a lost response can already have created the order.
		// Idempotency is the note-attribute lookup before the next create.
		if method == http.MethodPost && path == "/api/orders" {
			return err
		}
		if !isTransientShopify(err) || attempt == attempts {
			return err
		}
	}
	return last
}

func (c *ShopifyClient) doJSONOnce(ctx context.Context, method, path string, q url.Values, body []byte, dest any) error {
	if c.BaseURL == "" {
		return fmt.Errorf("SHOPIFY_HTTP_BASE is empty")
	}
	u := c.BaseURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 300 {
		return &HTTPStatusError{Method: method, Path: path, Status: res.StatusCode, Body: strings.TrimSpace(string(raw))}
	}
	if dest == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dest)
}

func (c *ShopifyClient) ListShops(ctx context.Context) ([]ShopifyShop, error) {
	var payload struct {
		Shops []ShopifyShop `json:"shops"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/shops", nil, nil, &payload); err != nil {
		return nil, err
	}
	return payload.Shops, nil
}

// ShopifyLocation is one location from govel-shopify GET /api/locations.
// ID is the Shopify location id as a decimal string so the browser does not
// round it. Name, Active, and Primary come from the connector response.
type ShopifyLocation struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Active  bool   `json:"active"`
	Primary bool   `json:"primary"`
}

// ListLocations reads locations for one shop already stored on govel-shopify.
// It calls GET /api/locations?govel_shop_id= and does not use a Shopify token.
func (c *ShopifyClient) ListLocations(ctx context.Context, govelShopID string) ([]ShopifyLocation, error) {
	govelShopID = strings.TrimSpace(govelShopID)
	if govelShopID == "" {
		return nil, fmt.Errorf("govel_shop_id required")
	}
	q := url.Values{}
	q.Set("govel_shop_id", govelShopID)
	var payload struct {
		Locations []json.RawMessage `json:"locations"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/locations", q, nil, &payload); err != nil {
		return nil, err
	}
	out := make([]ShopifyLocation, 0, len(payload.Locations))
	for _, raw := range payload.Locations {
		loc, ok := decodeShopifyLocation(raw)
		if !ok {
			continue
		}
		out = append(out, loc)
	}
	return out, nil
}

// decodeShopifyLocation reads the connector's Go default field names (ID, Name)
// and the same names in lower case. A missing or non-positive id is skipped.
func decodeShopifyLocation(raw json.RawMessage) (ShopifyLocation, bool) {
	var body struct {
		ID           json.Number `json:"ID"`
		IDLower      json.Number `json:"id"`
		Name         string      `json:"Name"`
		NameLower    string      `json:"name"`
		Active       *bool       `json:"Active"`
		ActiveLower  *bool       `json:"active"`
		Primary      *bool       `json:"Primary"`
		PrimaryLower *bool       `json:"primary"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return ShopifyLocation{}, false
	}
	id, ok := positiveLocationID(body.ID)
	if !ok {
		id, ok = positiveLocationID(body.IDLower)
	}
	if !ok {
		return ShopifyLocation{}, false
	}
	name := body.Name
	if name == "" {
		name = body.NameLower
	}
	return ShopifyLocation{
		ID:      id,
		Name:    name,
		Active:  boolPtr(body.Active, body.ActiveLower, true),
		Primary: boolPtr(body.Primary, body.PrimaryLower, false),
	}, true
}

func positiveLocationID(n json.Number) (string, bool) {
	s := strings.TrimSpace(n.String())
	if s == "" {
		return "", false
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 {
		return "", false
	}
	return strconv.FormatInt(v, 10), true
}

func boolPtr(primary, fallback *bool, def bool) bool {
	if primary != nil {
		return *primary
	}
	if fallback != nil {
		return *fallback
	}
	return def
}

// ListProductsByTitle reads one live Shopify page for a title. The cached
// catalog does not contain every ffhead "Bestand {article}" product.
func (c *ShopifyClient) ListProductsByTitle(ctx context.Context, govelShopID, title string) ([]ShopifyProduct, error) {
	q := url.Values{}
	q.Set("govel_shop_id", govelShopID)
	q.Set("limit", "10")
	q.Set("status", "any")
	q.Set("live", "1")
	q.Set("title", title)
	var payload struct {
		Products []ShopifyProduct `json:"products"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/products", q, nil, &payload); err != nil {
		return nil, err
	}
	return payload.Products, nil
}

func (c *ShopifyClient) ListProducts(ctx context.Context, govelShopID string, limit int) ([]ShopifyProduct, error) {
	products, _, err := c.listProductsPage(ctx, govelShopID, limit, "")
	return products, err
}

func (c *ShopifyClient) listProductsPage(ctx context.Context, govelShopID string, limit int, pageInfo string) ([]ShopifyProduct, string, error) {
	if limit <= 0 {
		limit = 250
	}
	q := url.Values{}
	q.Set("govel_shop_id", govelShopID)
	q.Set("limit", strconv.Itoa(limit))
	q.Set("status", "any")
	if pageInfo != "" {
		q.Set("page_info", pageInfo)
	}
	var payload struct {
		Products     []ShopifyProduct `json:"products"`
		NextPageInfo string           `json:"next_page_info"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/products", q, nil, &payload); err != nil {
		return nil, pageInfo, err
	}
	return payload.Products, payload.NextPageInfo, nil
}

// ListAllProducts follows next_page_info until the catalog is exhausted.
// A page cap returns an error instead of a silent partial success.
func (c *ShopifyClient) ListAllProducts(ctx context.Context, govelShopID string) ([]ShopifyProduct, error) {
	var all []ShopifyProduct
	page := ""
	for i := 0; i < maxListPages; i++ {
		batch, next, err := c.listProductsPage(ctx, govelShopID, 250, page)
		if err != nil {
			if page != "" {
				return all, fmt.Errorf("list products page %s: %w", page, err)
			}
			return all, err
		}
		all = append(all, batch...)
		if next == "" || next == page {
			return all, nil
		}
		page = next
	}
	return all, fmt.Errorf("product list stopped at page cap %d (resume page_info=%s)", maxListPages, page)
}

// UniqueProductVendors returns the vendor names present on products.
// Empty vendors are dropped. The same name with different case or surrounding
// space is one vendor. The result is sorted without regard to case.
func UniqueProductVendors(products []ShopifyProduct) []string {
	seen := map[string]struct{}{}
	var names []string
	for _, product := range products {
		name := strings.TrimSpace(product.Vendor)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		return strings.ToLower(names[i]) < strings.ToLower(names[j])
	})
	return names
}

// ListVendors reads the vendors that already exist on one govel shop.
// It uses that shop's product catalog. No vendor name is added by the plugin.
func (c *ShopifyClient) ListVendors(ctx context.Context, govelShopID string) ([]string, error) {
	id := strings.TrimSpace(govelShopID)
	if id == "" {
		return nil, fmt.Errorf("govel_shop_id is required")
	}
	products, err := c.ListAllProducts(ctx, id)
	if err != nil {
		return nil, err
	}
	vendors := UniqueProductVendors(products)
	if vendors == nil {
		vendors = []string{}
	}
	return vendors, nil
}

// GetShopCapabilities checks use-cases against the shop's granted_scopes.
// Empty granted_scopes → GrantedUnknown (legacy allow on the shopify side).
func (c *ShopifyClient) GetShopCapabilities(ctx context.Context, govelShopID string, useCaseIDs []string) ([]ShopCapability, error) {
	q := url.Values{}
	for _, id := range useCaseIDs {
		q.Add("use_case_id", id)
	}
	var payload struct {
		Capabilities []ShopCapability `json:"capabilities"`
	}
	path := "/api/shops/" + url.PathEscape(govelShopID) + "/capabilities"
	if err := c.doJSON(ctx, http.MethodGet, path, q, nil, &payload); err != nil {
		return nil, err
	}
	return payload.Capabilities, nil
}

// RequireUseCase fails when the shop declares granted_scopes that do not cover the use-case.
// Legacy shops with empty granted_scopes are allowed (govel-shopify treats them as unknown).
func (c *ShopifyClient) RequireUseCase(ctx context.Context, govelShopID, useCaseID string) error {
	caps, err := c.GetShopCapabilities(ctx, govelShopID, []string{useCaseID})
	if err != nil {
		// If capabilities endpoint is unreachable, let the write call fail with its own error.
		return fmt.Errorf("check capabilities for %s: %w", govelShopID, err)
	}
	for _, cap := range caps {
		if cap.UseCaseID != useCaseID {
			continue
		}
		if cap.GrantedUnknown || cap.Satisfied {
			return nil
		}
		missing := strings.Join(cap.MissingScopes, ", ")
		if missing == "" {
			missing = "unknown"
		}
		return fmt.Errorf("shop %s missing scopes for %s: %s (set granted_scopes on govel-shopify shop)", govelShopID, useCaseID, missing)
	}
	return fmt.Errorf("shop %s: use-case %s not reported by capabilities", govelShopID, useCaseID)
}

// SetInventoryQuantity calls POST /api/inventory/set (catalog.inventory_write).
// locationID must be the mapped Shopify location. Zero is rejected so the primary location is never implied.
func (c *ShopifyClient) SetInventoryQuantity(ctx context.Context, govelShopID, variantID string, qty int32, locationID int64) error {
	if locationID <= 0 {
		return fmt.Errorf("location_id is required (refusing to omit it and hit the primary location)")
	}
	body := map[string]any{
		"govel_shop_id": govelShopID,
		"variant_id":    variantID,
		"quantity":      qty,
		"location_id":   locationID,
	}
	return c.doJSON(ctx, http.MethodPost, "/api/inventory/set", nil, body, nil)
}

// UpdateProductAttributes calls PATCH /api/products/{id} (catalog.product_write).
func (c *ShopifyClient) UpdateProductAttributes(ctx context.Context, govelShopID, productID, variantID string, attrs map[string]any) error {
	payload := map[string]any{
		"govel_shop_id": govelShopID,
		"attributes":    attrs,
	}
	if variantID != "" {
		payload["variant_id"] = variantID
	}
	path := "/api/products/" + url.PathEscape(productID)
	return c.doJSON(ctx, http.MethodPatch, path, nil, payload, nil)
}

// CreateProduct calls POST /api/products (catalog.product_write) for create-missing flows.
func (c *ShopifyClient) CreateProduct(ctx context.Context, govelShopID string, in CreateProductInput) (*ShopifyProduct, error) {
	body := map[string]any{
		"govel_shop_id": govelShopID,
		"title":         in.Title,
		"body_html":     in.BodyHTML,
		"vendor":        in.Vendor,
		"product_type":  in.ProductType,
		"tags":          in.Tags,
		"status":        in.Status,
	}
	if in.Status == "" {
		body["status"] = "draft"
	}
	variants := make([]map[string]any, 0, len(in.Variants))
	for _, v := range in.Variants {
		row := map[string]any{
			"title":   v.Title,
			"sku":     v.SKU,
			"price":   v.Price,
			"barcode": v.Barcode,
		}
		if v.Option1 != "" {
			row["option1"] = v.Option1
		}
		if v.Option2 != "" {
			row["option2"] = v.Option2
		}
		if v.Option3 != "" {
			row["option3"] = v.Option3
		}
		variants = append(variants, row)
	}
	if len(variants) > 0 {
		body["variants"] = variants
	}
	if len(in.Images) > 0 {
		body["images"] = in.Images
	}
	if len(in.Metafields) > 0 {
		body["metafields"] = in.Metafields
	}
	var out ShopifyProduct
	if err := c.doJSON(ctx, http.MethodPost, "/api/products", nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func addressJSON(a *ShopifyAddress) map[string]any {
	if a == nil {
		return nil
	}
	return map[string]any{
		"name": a.Name, "company": a.Company, "address1": a.Address1, "address2": a.Address2,
		"city": a.City, "province": a.Province, "country": a.Country, "zip": a.Zip, "phone": a.Phone,
	}
}

// ListOrders calls GET /api/orders.
func (c *ShopifyClient) ListOrders(ctx context.Context, govelShopID, status, financialStatus string, limit int) ([]ShopifyOrder, error) {
	orders, _, err := c.listOrdersPage(ctx, govelShopID, status, financialStatus, limit, "", false)
	return orders, err
}

func (c *ShopifyClient) listOrdersPage(ctx context.Context, govelShopID, status, financialStatus string, limit int, pageInfo string, live bool) ([]ShopifyOrder, string, error) {
	if limit <= 0 {
		limit = 250
	}
	q := url.Values{}
	q.Set("govel_shop_id", govelShopID)
	q.Set("limit", strconv.Itoa(limit))
	if status != "" {
		q.Set("status", status)
	}
	if financialStatus != "" {
		q.Set("financial_status", financialStatus)
	}
	if pageInfo != "" {
		q.Set("page_info", pageInfo)
	}
	if live {
		q.Set("live", "1")
	}
	var payload struct {
		Orders       []ShopifyOrder `json:"orders"`
		NextPageInfo string         `json:"next_page_info"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/orders", q, nil, &payload); err != nil {
		return nil, pageInfo, err
	}
	return payload.Orders, payload.NextPageInfo, nil
}

// ListAllOrders pages past the old 50-order cap. Hitting the page cap is an error.
func (c *ShopifyClient) ListAllOrders(ctx context.Context, govelShopID, status, financialStatus string) ([]ShopifyOrder, error) {
	return c.listAllOrders(ctx, govelShopID, status, financialStatus, false)
}

// ListAllOrdersLive is ListAllOrders against Shopify, not the connector cache.
func (c *ShopifyClient) ListAllOrdersLive(ctx context.Context, govelShopID, status, financialStatus string) ([]ShopifyOrder, error) {
	return c.listAllOrders(ctx, govelShopID, status, financialStatus, true)
}

// ListOrdersByTag reads one live Shopify page for a tag. The cached order list
// does not contain every fulfilled ffhead order.
func (c *ShopifyClient) ListOrdersByTag(ctx context.Context, govelShopID, tag string) ([]ShopifyOrder, error) {
	q := url.Values{}
	q.Set("govel_shop_id", govelShopID)
	q.Set("limit", "15")
	q.Set("status", "any")
	q.Set("live", "1")
	q.Set("tag", tag)
	var payload struct {
		Orders []ShopifyOrder `json:"orders"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/orders", q, nil, &payload); err != nil {
		return nil, err
	}
	return payload.Orders, nil
}

func (c *ShopifyClient) listAllOrders(ctx context.Context, govelShopID, status, financialStatus string, live bool) ([]ShopifyOrder, error) {
	var all []ShopifyOrder
	page := ""
	for i := 0; i < maxListPages; i++ {
		batch, next, err := c.listOrdersPage(ctx, govelShopID, status, financialStatus, 250, page, live)
		if err != nil {
			if page != "" {
				return all, fmt.Errorf("list orders page %s: %w", page, err)
			}
			return all, err
		}
		all = append(all, batch...)
		if next == "" || next == page {
			return all, nil
		}
		page = next
	}
	return all, fmt.Errorf("order list stopped at page cap %d (resume page_info=%s)", maxListPages, page)
}

// FindOrderByNoteAttribute pages source orders for syncio_dest_order_id so a retry
// after a lost mapping row does not create a second order.
func (c *ShopifyClient) FindOrderByNoteAttribute(ctx context.Context, govelShopID, name, value string) (*ShopifyOrder, error) {
	page := ""
	for i := 0; i < maxListPages; i++ {
		orders, next, err := c.listOrdersPage(ctx, govelShopID, "any", "", 250, page, false)
		if err != nil {
			return nil, err
		}
		for i := range orders {
			if orderHasNote(orders[i], name, value) {
				return &orders[i], nil
			}
		}
		if next == "" || next == page || len(orders) == 0 {
			return nil, nil
		}
		page = next
	}
	return nil, nil
}

func orderHasNote(o ShopifyOrder, name, value string) bool {
	for _, na := range o.noteAttributes() {
		if na.name() == name && na.value() == value {
			return true
		}
	}
	return false
}

type inventoryLevel struct {
	VariantID int64
	Available int32
	UpdatedAt time.Time
	KnownAt   bool
}

// ListInventoryLevels reads per-location available qty. A 404 means the proxy has no levels route.
// Inventory sync then reads mapped variants and does not use product InventoryQuantity.
// A timeout is a failed location list. Inventory sync does not treat it as an empty map.
func (c *ShopifyClient) ListInventoryLevels(ctx context.Context, govelShopID, locationID string) (map[int64]inventoryLevel, error) {
	q := url.Values{}
	q.Set("govel_shop_id", govelShopID)
	q.Set("location_id", locationID)
	var payload struct {
		Levels []struct {
			VariantID      int64  `json:"VariantID"`
			VariantIDLower int64  `json:"variant_id"`
			Available      int32  `json:"Available"`
			AvailableLower int32  `json:"available"`
			UpdatedAt      string `json:"UpdatedAt"`
			UpdatedAtLower string `json:"updated_at"`
		} `json:"levels"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/inventory/levels", q, nil, &payload); err != nil {
		return nil, err
	}
	out := make(map[int64]inventoryLevel, len(payload.Levels))
	for _, lv := range payload.Levels {
		id := lv.VariantID
		if id == 0 {
			id = lv.VariantIDLower
		}
		qty := lv.Available
		if lv.VariantID == 0 && lv.VariantIDLower != 0 {
			qty = lv.AvailableLower
		}
		row := inventoryLevel{VariantID: id, Available: qty}
		raw := lv.UpdatedAt
		if raw == "" {
			raw = lv.UpdatedAtLower
		}
		if t, ok := parseShopifyTime(raw); ok {
			row.UpdatedAt = t
			row.KnownAt = true
		}
		if id != 0 {
			out[id] = row
		}
	}
	return out, nil
}

// ListVariantInventoryLevels reads warehouse qty for named variants.
// The stock gate uses this path for the order lines. Missing is not qty 0.
func (c *ShopifyClient) ListVariantInventoryLevels(ctx context.Context, govelShopID, locationID string, variantIDs []int64) (map[int64]inventoryLevel, error) {
	q := url.Values{}
	q.Set("govel_shop_id", govelShopID)
	q.Set("location_id", locationID)
	for _, id := range variantIDs {
		if id != 0 {
			q.Add("variant_id", strconv.FormatInt(id, 10))
		}
	}
	var payload struct {
		Levels []struct {
			VariantID      int64  `json:"VariantID"`
			VariantIDLower int64  `json:"variant_id"`
			Available      int32  `json:"Available"`
			AvailableLower int32  `json:"available"`
			UpdatedAt      string `json:"UpdatedAt"`
			UpdatedAtLower string `json:"updated_at"`
		} `json:"levels"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/inventory/levels", q, nil, &payload); err != nil {
		return nil, err
	}
	out := make(map[int64]inventoryLevel, len(payload.Levels))
	for _, lv := range payload.Levels {
		id := lv.VariantID
		if id == 0 {
			id = lv.VariantIDLower
		}
		qty := lv.Available
		if lv.VariantID == 0 && lv.VariantIDLower != 0 {
			qty = lv.AvailableLower
		}
		if id == 0 {
			continue
		}
		row := inventoryLevel{VariantID: id, Available: qty}
		raw := lv.UpdatedAt
		if raw == "" {
			raw = lv.UpdatedAtLower
		}
		if t, ok := parseShopifyTime(raw); ok {
			row.UpdatedAt = t
			row.KnownAt = true
		}
		out[id] = row
	}
	return out, nil
}

func parseShopifyTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05Z07:00", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func (v ShopifyVariant) updatedAt() (time.Time, bool) {
	if t, ok := parseShopifyTime(v.UpdatedAt); ok {
		return t, true
	}
	return parseShopifyTime(v.UpdatedAtLower)
}

func createOrderAmount(items []CreateOrderLineItem) (string, error) {
	total := new(big.Rat)
	for _, item := range items {
		rawPrice := strings.TrimSpace(item.Price)
		if rawPrice == "" {
			return "", fmt.Errorf("invalid line item price %q", item.Price)
		}
		price, ok := new(big.Rat).SetString(rawPrice)
		if !ok {
			return "", fmt.Errorf("invalid line item price %q", item.Price)
		}
		quantity := new(big.Rat).SetInt64(int64(item.Quantity))
		total.Add(total, new(big.Rat).Mul(price, quantity))
	}
	return total.FloatString(2), nil
}

// CreateOrder calls POST /api/orders (orders.write) — typically on the source/fulfillment shop.
func (c *ShopifyClient) CreateOrder(ctx context.Context, govelShopID string, in CreateOrderInput) (*ShopifyOrder, error) {
	body := map[string]any{
		"govel_shop_id":            govelShopID,
		"email":                    in.Email,
		"financial_status":         in.FinancialStatus,
		"note":                     in.Note,
		"tags":                     in.Tags,
		"send_receipt":             in.SendReceipt,
		"send_fulfillment_receipt": in.SendFulfillmentReceipt,
		"inventory_behaviour":      in.InventoryBehaviour,
	}
	if in.FinancialStatus == "" {
		body["financial_status"] = "paid"
	}
	if in.InventoryBehaviour == "" {
		body["inventory_behaviour"] = "decrement_ignoring_policy"
	}
	if strings.EqualFold(strings.TrimSpace(in.FinancialStatus), "paid") || strings.TrimSpace(in.FinancialStatus) == "" {
		amount, err := createOrderAmount(in.LineItems)
		if err != nil {
			return nil, err
		}
		body["transactions"] = []map[string]string{{
			"kind":    "sale",
			"status":  "success",
			"gateway": "manual",
			"amount":  amount,
		}}
	}
	items := make([]map[string]any, 0, len(in.LineItems))
	for _, li := range in.LineItems {
		items = append(items, map[string]any{
			"variant_id": li.VariantID,
			"quantity":   li.Quantity,
			"title":      li.Title,
			"price":      li.Price,
			"sku":        li.SKU,
		})
	}
	body["line_items"] = items
	if ship := addressJSON(in.ShippingAddress); ship != nil {
		body["shipping_address"] = ship
	}
	if bill := addressJSON(in.BillingAddress); bill != nil {
		body["billing_address"] = bill
	}
	if len(in.NoteAttributes) > 0 {
		body["note_attributes"] = in.NoteAttributes
	}
	var out ShopifyOrder
	if err := c.doJSON(ctx, http.MethodPost, "/api/orders", nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListFulfillments calls GET /api/orders/{id}/fulfillments.
func (c *ShopifyClient) ListFulfillments(ctx context.Context, govelShopID string, orderID int64) ([]ShopifyFulfillment, error) {
	q := url.Values{}
	q.Set("govel_shop_id", govelShopID)
	path := "/api/orders/" + strconv.FormatInt(orderID, 10) + "/fulfillments"
	var payload struct {
		Fulfillments []ShopifyFulfillment `json:"fulfillments"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, q, nil, &payload); err != nil {
		return nil, err
	}
	return payload.Fulfillments, nil
}

// MarkOrderInProgress asks govel-shopify to move the destination order's fulfillment
// orders to in progress ("In Bearbeitung"). It does not fulfill the source order.
func (c *ShopifyClient) MarkOrderInProgress(ctx context.Context, govelShopID string, orderID int64) error {
	body := map[string]any{
		"govel_shop_id":      govelShopID,
		"fulfillment_status": "in_progress",
	}
	path := "/api/orders/" + strconv.FormatInt(orderID, 10) + "/in-progress"
	return c.doJSON(ctx, http.MethodPost, path, nil, body, nil)
}

// AddOrderTags asks govel-shopify to add tags to an existing order.
// Tags already on the order stay in place.
func (c *ShopifyClient) AddOrderTags(ctx context.Context, govelShopID string, orderID int64, tags []string) error {
	body := map[string]any{
		"govel_shop_id": govelShopID,
		"tags":          tags,
	}
	path := "/api/orders/" + strconv.FormatInt(orderID, 10) + "/tags"
	return c.doJSON(ctx, http.MethodPost, path, nil, body, nil)
}

// FulfillLine is one variant quantity to fulfill on an existing order.
type FulfillLine struct {
	VariantID int64 `json:"variant_id"`
	Quantity  int32 `json:"quantity"`
}

// GetOrder calls GET /api/orders/{id}.
func (c *ShopifyClient) GetOrder(ctx context.Context, govelShopID string, orderID int64) (*ShopifyOrder, error) {
	q := url.Values{}
	q.Set("govel_shop_id", govelShopID)
	path := "/api/orders/" + strconv.FormatInt(orderID, 10)
	var out ShopifyOrder
	if err := c.doJSON(ctx, http.MethodGet, path, q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FulfillOrderLines calls POST /api/orders/{id}/fulfill-lines and fulfills only
// those variant quantities on the order.
func (c *ShopifyClient) FulfillOrderLines(ctx context.Context, govelShopID string, orderID int64, lines []FulfillLine) (*ShopifyFulfillment, error) {
	body := map[string]any{
		"govel_shop_id": govelShopID,
		"lines":         lines,
	}
	path := "/api/orders/" + strconv.FormatInt(orderID, 10) + "/fulfill-lines"
	var out ShopifyFulfillment
	if err := c.doJSON(ctx, http.MethodPost, path, nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateFulfillment calls POST /api/orders/{id}/fulfillments (orders.fulfillment_write).
func (c *ShopifyClient) CreateFulfillment(ctx context.Context, govelShopID string, orderID int64, in CreateFulfillmentInput) (*ShopifyFulfillment, error) {
	body := map[string]any{
		"govel_shop_id":    govelShopID,
		"notify_customer":  in.NotifyCustomer,
		"tracking_company": in.TrackingCompany,
		"tracking_number":  in.TrackingNumber,
		"tracking_url":     in.TrackingURL,
	}
	path := "/api/orders/" + strconv.FormatInt(orderID, 10) + "/fulfillments"
	var out ShopifyFulfillment
	if err := c.doJSON(ctx, http.MethodPost, path, nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateFulfillmentTracking calls POST /api/fulfillments/{id}/tracking.
func (c *ShopifyClient) UpdateFulfillmentTracking(ctx context.Context, govelShopID string, fulfillmentID int64, in CreateFulfillmentInput) (*ShopifyFulfillment, error) {
	body := map[string]any{
		"govel_shop_id":    govelShopID,
		"notify_customer":  in.NotifyCustomer,
		"tracking_company": in.TrackingCompany,
		"tracking_number":  in.TrackingNumber,
		"tracking_url":     in.TrackingURL,
	}
	path := "/api/fulfillments/" + strconv.FormatInt(fulfillmentID, 10) + "/tracking"
	var out ShopifyFulfillment
	if err := c.doJSON(ctx, http.MethodPost, path, nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OrderHoldState is the fulfillment-order hold view from govel-shopify.
type OrderHoldState struct {
	OrderID int64 `json:"order_id"`
	OnHold  bool  `json:"on_hold"`
}

// ListOrderHolds calls GET /api/orders/{id}/holds.
func (c *ShopifyClient) ListOrderHolds(ctx context.Context, govelShopID string, orderID int64) (OrderHoldState, error) {
	q := url.Values{}
	q.Set("govel_shop_id", govelShopID)
	path := "/api/orders/" + strconv.FormatInt(orderID, 10) + "/holds"
	var out OrderHoldState
	err := c.doJSON(ctx, http.MethodGet, path, q, nil, &out)
	return out, err
}

// ReleaseOrderHold calls POST /api/orders/{id}/release-hold.
// Released is how many fulfillment orders left on_hold.
func (c *ShopifyClient) ReleaseOrderHold(ctx context.Context, govelShopID string, orderID int64) (int, error) {
	body := map[string]any{"govel_shop_id": govelShopID}
	path := "/api/orders/" + strconv.FormatInt(orderID, 10) + "/release-hold"
	var out struct {
		Released int `json:"released"`
	}
	if err := c.doJSON(ctx, http.MethodPost, path, nil, body, &out); err != nil {
		return 0, err
	}
	return out.Released, nil
}
