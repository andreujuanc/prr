package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andreujuanc/prr/internal/update"
	"github.com/andreujuanc/prr/internal/version"
)

// latestServer answers github.com/<repo>/releases/latest with a redirect
// to tag's page, as GitHub does.
func latestServer(t *testing.T, tag string) *update.Updater {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/"+update.Repo+"/releases/latest" {
			http.Redirect(w, r, "/"+update.Repo+"/releases/tag/"+tag, http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	u := update.New()
	u.Web, u.HTTP, u.Cache = srv.URL, srv.Client(), ""
	return u
}

// TestUpdateCmd: prr update says what it found, and installs nothing it
// should not (an older or equal release, or over a dev build without
// --force: any of those reaching Install would fail on the missing
// assets).
func TestUpdateCmd(t *testing.T) {
	if !update.Supported() {
		t.Skip("prr update is Linux only")
	}
	defer func(v string) { version.Version = v }(version.Version)
	for _, c := range []struct {
		running string
		args    []string
		want    string // in stdout, or in the error with "error: "
	}{
		{"v1.16.0", []string{"--check"}, "prr v1.16.0 → v1.17.0 available: prr update"},
		{"v1.17.0", []string{"--check"}, "prr v1.17.0 is up to date"},
		{"", []string{"--check"}, "(a local build); latest release v1.17.0"},
		{"v1.17.0", nil, "prr v1.17.0 is up to date"},
		{"", nil, "error: this prr is a local build"},
		{"v1.18.0", []string{"--force"}, "error: the latest release v1.17.0 is older than this prr v1.18.0"},
		{"v1.17.0", []string{"--bogus"}, `error: prr update: unknown argument "--bogus"`},
	} {
		version.Version = c.running
		var stdout, stderr bytes.Buffer
		err := updateCmd(context.Background(), latestServer(t, "v1.17.0"), c.args, &stdout, &stderr)
		got := stdout.String()
		if err != nil {
			got = "error: " + err.Error()
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("running %q, prr update %v: %q, want %q", c.running, c.args, got, c.want)
		}
	}
}
