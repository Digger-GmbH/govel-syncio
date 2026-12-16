package syncio

import "testing"

func TestResolveShopifyBase(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		inCluster bool
		want      string
	}{
		{name: "local default", raw: "", inCluster: false, want: "http://127.0.0.1:8081"},
		{name: "local explicit loopback", raw: "http://127.0.0.1:8081", inCluster: false, want: "http://127.0.0.1:8081"},
		{name: "cluster empty", raw: "", inCluster: true, want: "http://govel-govelshopify:8080"},
		{name: "cluster manifest default", raw: "http://127.0.0.1:8081", inCluster: true, want: "http://govel-govelshopify:8080"},
		{name: "cluster localhost", raw: "http://localhost:8081/", inCluster: true, want: "http://govel-govelshopify:8080"},
		{name: "cluster ipv6 loopback", raw: "http://[::1]:8081", inCluster: true, want: "http://govel-govelshopify:8080"},
		{name: "explicit service kept", raw: "http://govel-govelshopify:8080/", inCluster: true, want: "http://govel-govelshopify:8080"},
		{name: "explicit other host kept", raw: "http://shopify.internal:8080", inCluster: true, want: "http://shopify.internal:8080"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveShopifyBase(tc.raw, tc.inCluster)
			if got != tc.want {
				t.Fatalf("ResolveShopifyBase(%q, %v) = %q, want %q", tc.raw, tc.inCluster, got, tc.want)
			}
		})
	}
}
