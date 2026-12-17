package syncio

import (
	"strings"
	"testing"
)

func TestHTMLErrorDoesNotKeepTheDocument(t *testing.T) {
	err := &HTTPStatusError{
		Method: "GET",
		Path:   "/api/inventory/levels",
		Status: 403,
		Body:   "<!DOCTYPE html> <!--[if lt IE 7]> <html class=\"no-js ie6 oldie\" lang=\"en-US\">",
	}
	msg := err.Error()
	if strings.Contains(msg, "<!DOCTYPE") || strings.Contains(msg, "ie6") || strings.Contains(msg, "<!--[if") {
		t.Fatalf("document leaked into the error: %s", msg)
	}
	if !strings.Contains(msg, "HTTP 403 HTML page instead of JSON") {
		t.Fatalf("msg %q", msg)
	}
	if got := ReadableFailure(err.Body); got != "HTML page instead of JSON" {
		t.Fatalf("readable %q", got)
	}
}
