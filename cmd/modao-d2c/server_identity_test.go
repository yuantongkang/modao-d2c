package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

func TestServerIdentityStableAndTLSVerified(t *testing.T) {
	dir := t.TempDir()
	certificate, token, err := loadServerIdentity(dir, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := validateToken(token); err != nil {
		t.Fatal(err)
	}
	serverRaw, err := securefs.ReadPrivateFile(filepath.Join(dir, "server.json"), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	clientRaw, err := securefs.ReadPrivateFile(filepath.Join(dir, "client.json"), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(clientRaw, []byte("127.0.0.1")) || bytes.Contains(clientRaw, []byte("PRIVATE KEY")) {
		t.Fatal("client.json 泄露地址或私钥")
	}
	var client clientIdentityFile
	if err := json.Unmarshal(clientRaw, &client); err != nil {
		t.Fatal(err)
	}
	certificate2, token2, err := loadServerIdentity(dir, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	serverRaw2, _ := securefs.ReadPrivateFile(filepath.Join(dir, "server.json"), 64<<10)
	if token != token2 || !bytes.Equal(serverRaw, serverRaw2) ||
		!bytes.Equal(certificate.Certificate[0], certificate2.Certificate[0]) {
		t.Fatal("服务端身份在重启后发生变化")
	}
	clientTLS, token3, err := loadClientIdentity(filepath.Join(dir, "client.json"))
	if err != nil {
		t.Fatal(err)
	}
	if token3 != token {
		t.Fatal("客户端与服务端 token 不一致")
	}
	if clientTLS.InsecureSkipVerify {
		t.Fatal("客户端关闭了 TLS 校验")
	}
	leaf, _ := x509.ParseCertificate(certificate.Certificate[0])
	if err := leaf.VerifyHostname("127.0.0.1"); err != nil {
		t.Fatal(err)
	}

	base := &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	if err := roundTripTLS(t, base, clientTLS, token, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, "ok")
	})); err != nil {
		t.Fatal(err)
	}

	otherDir := t.TempDir()
	other, _, err := loadServerIdentity(otherDir, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := roundTripTLS(t, &tls.Config{Certificates: []tls.Certificate{other}, MinVersion: tls.VersionTLS12}, clientTLS, token, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})); err == nil {
		t.Fatal("客户端错误信任了未配对证书")
	}
}

func TestServerIdentityDoesNotOverwriteInvalidCredentials(t *testing.T) {
	bad := []byte(`{"schemaVersion":1,"certificate":"bad","token":"bad"}`)
	for _, name := range []string{"client.json", "server.json"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			if err := securefs.WritePrivateFile(path, bad); err != nil {
				t.Fatal(err)
			}
			if _, _, err := loadServerIdentity(dir, "127.0.0.1"); err == nil {
				t.Fatalf("已有损坏的 %s 时应失败", name)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(bad, after) {
				t.Fatalf("损坏的 %s 被覆盖", name)
			}
		})
	}
}

func TestServerIdentityRejectsMissingOrWrongHost(t *testing.T) {
	for _, host := range []string{"", "http://127.0.0.1", "0.0.0.0", "example.com"} {
		if _, _, err := loadServerIdentity(t.TempDir(), host); err == nil {
			t.Fatalf("host %q 应失败", host)
		}
	}
}

func roundTripTLS(t *testing.T, serverTLS, clientTLS *tls.Config, token string, handler http.Handler) error {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsListener := tls.NewListener(listener, serverTLS.Clone())
	server := &http.Server{Handler: handler}
	done := make(chan error, 1)
	go func() { done <- server.Serve(tlsListener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})

	transport := &http.Transport{TLSClientConfig: clientTLS.Clone()}
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	request, _ := http.NewRequest(http.MethodGet, "https://"+listener.Addr().String(), nil)
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	response, err := client.Do(request)
	if err == nil {
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		if response.StatusCode != http.StatusOK || string(body) != "ok" {
			err = &identityTestHTTPError{status: response.StatusCode}
		}
	}
	server.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
	}
	return err
}

type identityTestHTTPError struct{ status int }

func (identityTestHTTPError) Error() string { return "unexpected HTTPS response" }
