package oidc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

func TestProviderErrorDropsProviderResponseText(t *testing.T) {
	const leaked = "code=secret-authorization-code"
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{
			name: "token endpoint error",
			err: &oauth2.RetrieveError{
				Response: &http.Response{StatusCode: http.StatusBadRequest}, Body: []byte(leaked),
				ErrorCode: "invalid_grant", ErrorDescription: leaked,
			},
			want: "exchange authorization code failed: provider returned HTTP 400",
		},
		{
			name: "unreachable provider",
			err:  &url.Error{Op: "Post", URL: "https://id.example.com/token?" + leaked, Err: errors.New("connection refused")},
			want: "exchange authorization code failed: provider unreachable",
		},
		{
			name: "timeout",
			err:  fmt.Errorf("wrapped %s: %w", leaked, context.DeadlineExceeded),
			want: "exchange authorization code failed: timed out",
		},
		{
			name: "other provider response",
			err:  errors.New("oidc: unexpected response " + leaked),
			want: "exchange authorization code failed: invalid provider response",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := providerError("exchange authorization code", test.err).Error()
			if got != test.want || strings.Contains(got, "secret") {
				t.Fatalf("providerError = %q, want %q", got, test.want)
			}
		})
	}
}
