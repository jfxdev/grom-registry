package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func setOIDCEnvironment(t *testing.T, values map[string]string) {
	t.Helper()
	for _, name := range []string{
		"GROM_OIDC_ISSUER_URL", "GROM_OIDC_CLIENT_ID", "GROM_OIDC_CLIENT_SECRET", "GROM_OIDC_CLIENT_SECRET_FILE",
		"GROM_OIDC_DISPLAY_NAME", "GROM_OIDC_SCOPES", "GROM_OIDC_GROUPS_CLAIM", "GROM_OIDC_AUTO_CREATE_USERS",
	} {
		t.Setenv(name, values[name])
	}
}

func TestLoadOIDCConfiguration(t *testing.T) {
	setRequiredEnvironment(t)
	setOIDCEnvironment(t, nil)
	cfg, err := Load()
	if err != nil || cfg.OIDC.Enabled {
		t.Fatalf("OpenID Connect must be disabled by default: %#v %v", cfg.OIDC, err)
	}

	setOIDCEnvironment(t, map[string]string{
		"GROM_OIDC_ISSUER_URL": "http://localhost:1411", "GROM_OIDC_CLIENT_ID": "grom",
		"GROM_OIDC_DISPLAY_NAME": "Pocket ID", "GROM_OIDC_AUTO_CREATE_USERS": "true",
	})
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	want := OIDCConfig{
		Enabled: true, Issuer: "http://localhost:1411", ClientID: "grom", DisplayName: "Pocket ID",
		Scopes: []string{"openid", "email", "profile", "groups"}, GroupsClaim: "groups", AutoCreateUsers: true,
	}
	if !reflect.DeepEqual(cfg.OIDC, want) {
		t.Fatalf("OIDC = %#v, want %#v", cfg.OIDC, want)
	}

	secretFile := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secretFile, []byte("file-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setOIDCEnvironment(t, map[string]string{
		"GROM_OIDC_ISSUER_URL": "https://id.example.com", "GROM_OIDC_CLIENT_ID": "grom",
		"GROM_OIDC_CLIENT_SECRET_FILE": secretFile, "GROM_OIDC_SCOPES": "openid email", "GROM_OIDC_GROUPS_CLAIM": "roles",
	})
	cfg, err = Load()
	if err != nil || cfg.OIDC.ClientSecret != "file-secret" || cfg.OIDC.GroupsClaim != "roles" || len(cfg.OIDC.Scopes) != 2 {
		t.Fatalf("OIDC = %#v, %v", cfg.OIDC, err)
	}
}

func TestLoadRejectsInvalidOIDCConfiguration(t *testing.T) {
	secretFile := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secretFile, []byte("file-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	oversizedFile := filepath.Join(t.TempDir(), "oversized")
	if err := os.WriteFile(oversizedFile, []byte(strings.Repeat("s", 5000)), 0o600); err != nil {
		t.Fatal(err)
	}
	valid := map[string]string{"GROM_OIDC_ISSUER_URL": "https://id.example.com", "GROM_OIDC_CLIENT_ID": "grom"}
	with := func(changes map[string]string) map[string]string {
		values := map[string]string{}
		for key, value := range valid {
			values[key] = value
		}
		for key, value := range changes {
			values[key] = value
		}
		return values
	}
	tests := []struct {
		name    string
		profile string
		values  map[string]string
		wantErr string
	}{
		{name: "settings without issuer", values: map[string]string{"GROM_OIDC_CLIENT_ID": "grom"}, wantErr: "GROM_OIDC_ISSUER_URL is required"},
		{name: "missing client", values: map[string]string{"GROM_OIDC_ISSUER_URL": "https://id.example.com"}, wantErr: "GROM_OIDC_CLIENT_ID is required"},
		{name: "relative issuer", values: with(map[string]string{"GROM_OIDC_ISSUER_URL": "id.example.com"}), wantErr: "absolute URL"},
		{name: "issuer with query", values: with(map[string]string{"GROM_OIDC_ISSUER_URL": "https://id.example.com/?x=1"}), wantErr: "absolute URL"},
		{name: "strict HTTP issuer", profile: "strict", values: with(map[string]string{"GROM_OIDC_ISSUER_URL": "http://id.example.com"}), wantErr: "must use https"},
		{name: "two secrets", values: with(map[string]string{"GROM_OIDC_CLIENT_SECRET": "a", "GROM_OIDC_CLIENT_SECRET_FILE": secretFile}), wantErr: "only one of"},
		{name: "scopes without openid", values: with(map[string]string{"GROM_OIDC_SCOPES": "email profile"}), wantErr: "must include openid"},
		{name: "long display name", values: with(map[string]string{"GROM_OIDC_DISPLAY_NAME": strings.Repeat("x", 65)}), wantErr: "GROM_OIDC_DISPLAY_NAME"},
		{name: "claim with spaces", values: with(map[string]string{"GROM_OIDC_GROUPS_CLAIM": "my groups"}), wantErr: "single claim name"},
		{name: "invalid boolean", values: with(map[string]string{"GROM_OIDC_AUTO_CREATE_USERS": "yes"}), wantErr: "GROM_OIDC_AUTO_CREATE_USERS"},
		{name: "oversized secret file", values: with(map[string]string{"GROM_OIDC_CLIENT_SECRET_FILE": oversizedFile}), wantErr: "at most 4096 bytes"},
		{name: "missing secret file", values: with(map[string]string{"GROM_OIDC_CLIENT_SECRET_FILE": filepath.Join(t.TempDir(), "missing")}), wantErr: "could not be opened"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setRequiredEnvironment(t)
			if test.profile == "strict" {
				t.Setenv("GROM_DEPLOYMENT_PROFILE", "strict")
				t.Setenv("GROM_PUBLIC_URL", "https://grom.example.com")
				t.Setenv("GROM_SECURE_COOKIES", "true")
			}
			setOIDCEnvironment(t, test.values)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Load() error = %v, want %q", err, test.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), "file-secret") {
				t.Fatal("a configuration error exposed the secret")
			}
		})
	}
}
