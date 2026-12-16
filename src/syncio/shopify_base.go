package syncio

import (
	"net/url"
	"os"
	"strings"
)

// clusterShopifyHTTP is the govelShopify Service in the same namespace.
// HTTP listens on 8080. The gRPC peer port is 50051 and is not this URL.
const clusterShopifyHTTP = "http://govel-govelshopify:8080"

const localShopifyHTTP = "http://127.0.0.1:8081"

// ResolveShopifyBase picks the govel-shopify HTTP origin.
// A non-loopback SHOPIFY_HTTP_BASE is used as set.
// The manifest default http://127.0.0.1:8081 is local compose only.
// Inside a pod that address is syncio itself, the dial fails, and the host
// turns the plugin's 502 into the Govel 503 HTML page.
func ResolveShopifyBase(raw string, inCluster bool) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || isLoopbackHTTPBase(raw) {
		if inCluster {
			return clusterShopifyHTTP
		}
	}
	if raw == "" {
		return localShopifyHTTP
	}
	return strings.TrimRight(raw, "/")
}

// InKubernetes reports whether this process is running in a pod.
// KUBERNETES_SERVICE_HOST is set by the kubelet and is empty on compose.
func InKubernetes() bool {
	return strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_HOST")) != ""
}

func isLoopbackHTTPBase(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.Trim(strings.ToLower(u.Hostname()), "[]")
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
