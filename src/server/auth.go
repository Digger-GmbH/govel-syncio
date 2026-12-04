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

// ServeHTTP gates mutating requests on the host header X-Govel-Groups.
// Identity in the JSON body is ignored. CORS is not opened to *.
func (h *HTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if isMutatingMethod(r.Method) && !h.authorizeMutate(r) {
		writeErr(w, http.StatusForbidden, "admin or administration group required")
		return
	}
	h.Mux.ServeHTTP(w, r)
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
