package server

import (
	"context"
	"crypto/subtle"
	"net/http"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// pluginRoutePrefix is the host proxy path. The host strips it before proxying
// (stripMatchedRoutePrefix). Requests that still carry it — direct hits, or a
// host that did not strip — are served from the same routes.
const pluginRoutePrefix = "/plugins/govelSyncio"

// ServeHTTP gates mutating requests on the host header X-Govel-Groups.
// Identity in the JSON body is ignored. CORS is not opened to *.
// When the process has no database, mutations return 503 and sync does not run.
func (h *HTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r = requestWithoutPluginPrefix(r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if isMutatingMethod(r.Method) && !h.authorizeMutate(r) {
		writeErr(w, http.StatusForbidden, "admin or administration group required")
		return
	}
	if isMutatingMethod(r.Method) && h.syncDisabled() != "" {
		writeErr(w, http.StatusServiceUnavailable, h.syncDisabled())
		return
	}
	h.Mux.ServeHTTP(w, r)
}

func stripPluginPrefix(path string) string {
	switch {
	case path == pluginRoutePrefix || path == pluginRoutePrefix+"/":
		return "/"
	case strings.HasPrefix(path, pluginRoutePrefix+"/"):
		rest := strings.TrimPrefix(path, pluginRoutePrefix)
		if rest == "" {
			return "/"
		}
		return rest
	default:
		return path
	}
}

func requestWithoutPluginPrefix(r *http.Request) *http.Request {
	path := stripPluginPrefix(r.URL.Path)
	if path == r.URL.Path {
		return r
	}
	cloned := r.Clone(r.Context())
	u := *r.URL
	u.Path = path
	u.RawPath = ""
	cloned.URL = &u
	cloned.RequestURI = path
	if r.URL.RawQuery != "" {
		cloned.RequestURI += "?" + r.URL.RawQuery
	}
	return cloned
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func (h *HTTPServer) authorizeMutate(r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/api/webhooks/") && webhookSecretOK(r) {
		return true
	}
	return hasAdminGroup(r.Header.Values("X-Govel-Groups"))
}

func hasAdminGroup(values []string) bool {
	for _, raw := range values {
		for _, part := range strings.Split(raw, ",") {
			switch strings.ToLower(strings.TrimSpace(part)) {
			case "admin", "administration":
				return true
			}
		}
	}
	return false
}

func webhookSecretOK(r *http.Request) bool {
	secret := os.Getenv("SYNCIO_WEBHOOK_SECRET")
	if secret == "" {
		return false
	}
	got := r.Header.Get("X-Syncio-Webhook-Secret")
	if len(got) != len(secret) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(secret)) == 1
}

func mutatingRPC(fullMethod string) bool {
	switch {
	case strings.HasSuffix(fullMethod, "/UpsertConnection"),
		strings.HasSuffix(fullMethod, "/DeleteConnection"),
		strings.HasSuffix(fullMethod, "/SetAttributeToggles"),
		strings.HasSuffix(fullMethod, "/MapProductsBySku"),
		strings.HasSuffix(fullMethod, "/SyncInventory"),
		strings.HasSuffix(fullMethod, "/SyncProducts"),
		strings.HasSuffix(fullMethod, "/ForwardOrders"),
		strings.HasSuffix(fullMethod, "/SyncFulfillments"):
		return true
	default:
		return false
	}
}

// AdminUnaryInterceptor rejects mutating RPCs that do not carry X-Govel-Groups admin or administration.
func AdminUnaryInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if info == nil || !mutatingRPC(info.FullMethod) {
			return handler(ctx, req)
		}
		md, _ := metadata.FromIncomingContext(ctx)
		if !hasAdminGroup(md.Get("x-govel-groups")) {
			return nil, status.Error(codes.PermissionDenied, "X-Govel-Groups admin or administration required")
		}
		return handler(ctx, req)
	}
}
