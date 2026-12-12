package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

const identitySchemaVersion = 1

type serverIdentityFile struct {
	SchemaVersion int    `json:"schemaVersion"`
	Certificate   string `json:"certificate"`
	PrivateKey    string `json:"privateKey"`
	Token         string `json:"token"`
}

type clientIdentityFile struct {
	SchemaVersion int    `json:"schemaVersion"`
	Certificate   string `json:"certificate"`
	Token         string `json:"token"`
}

func createPairingFile(path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".pair-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(raw)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Link(file.Name(), path)
}

func loadServerIdentity(dir, host string) (tls.Certificate, string, error) {
	if strings.TrimSpace(dir) == "" {
		return tls.Certificate{}, "", fmt.Errorf("服务端凭证目录不能为空")
	}
	ip, err := identityIP(host)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return tls.Certificate{}, "", err
	}
	serverPath := filepath.Join(dir, "server.json")
	clientPath := filepath.Join(dir, "client.json")
	serverExists, err := privateIdentityExists(serverPath)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	clientExists, err := privateIdentityExists(clientPath)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if !serverExists {
		if clientExists {
			return tls.Certificate{}, "", fmt.Errorf("服务端凭证缺失但客户端凭证已存在，拒绝重新生成")
		}
		certificate, privateKey, token, err := generateServerIdentity(ip)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		err = createPairingFile(serverPath, serverIdentityFile{
			SchemaVersion: identitySchemaVersion,
			Certificate:   string(certificate),
			PrivateKey:    string(privateKey),
			Token:         token,
		})
		if err != nil && !os.IsExist(err) {
			return tls.Certificate{}, "", err
		}
	}

	raw, err := securefs.ReadPrivateFile(serverPath, 64<<10)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	var identity serverIdentityFile
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&identity); err != nil {
		return tls.Certificate{}, "", fmt.Errorf("服务端凭证无效：%w", err)
	}
	if identity.SchemaVersion != identitySchemaVersion {
		return tls.Certificate{}, "", fmt.Errorf("服务端凭证版本不受支持：%d", identity.SchemaVersion)
	}
	if err := validateToken(identity.Token); err != nil {
		return tls.Certificate{}, "", err
	}
	certificate, err := tls.X509KeyPair([]byte(identity.Certificate), []byte(identity.PrivateKey))
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("服务端证书与私钥不匹配：%w", err)
	}
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if err := validateServerLeaf(leaf, ip); err != nil {
		return tls.Certificate{}, "", err
	}
	certificate.Leaf = leaf

	if !clientExists {
		err := createPairingFile(clientPath, clientIdentityFile{
			SchemaVersion: identitySchemaVersion,
			Certificate:   identity.Certificate,
			Token:         identity.Token,
		})
		if err != nil && !os.IsExist(err) {
			return tls.Certificate{}, "", err
		}
	}
	if err := validateClientIdentity(clientPath, identity.Certificate, identity.Token); err != nil {
		return tls.Certificate{}, "", fmt.Errorf("客户端凭证与服务端不匹配：%w", err)
	}
	return certificate, identity.Token, nil
}

func loadClientIdentity(path string) (*tls.Config, string, error) {
	if strings.TrimSpace(path) == "" {
		return nil, "", fmt.Errorf("客户端凭证路径不能为空")
	}
	raw, err := securefs.ReadPrivateFile(path, 64<<10)
	if err != nil {
		return nil, "", err
	}
	var identity clientIdentityFile
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&identity); err != nil {
		return nil, "", fmt.Errorf("客户端凭证无效：%w", err)
	}
	if identity.SchemaVersion != identitySchemaVersion {
		return nil, "", fmt.Errorf("客户端凭证版本不受支持：%d", identity.SchemaVersion)
	}
	if err := validateToken(identity.Token); err != nil {
		return nil, "", err
	}
	block, rest := pem.Decode([]byte(identity.Certificate))
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, "", fmt.Errorf("客户端凭证中的证书无效")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, "", err
	}
	if err := validateCurrentCertificate(leaf); err != nil {
		return nil, "", err
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
	}, identity.Token, nil
}

func generateServerIdentity(ip net.IP) (certificatePEM, privateKeyPEM []byte, token string, err error) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, "", err
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return nil, nil, "", err
	}
	serial.Add(serial, big.NewInt(1))
	now := time.Now().UTC()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "modao-d2c server"},
		NotBefore:    now.Add(-5 * time.Minute),
		NotAfter:     now.AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{append(net.IP(nil), ip...)},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		return nil, nil, "", err
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		return nil, nil, "", err
	}
	randomToken := make([]byte, 32)
	if _, err := rand.Read(randomToken); err != nil {
		return nil, nil, "", err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER}),
		base64.RawURLEncoding.EncodeToString(randomToken), nil
}

func validateServerLeaf(leaf *x509.Certificate, ip net.IP) error {
	if err := validateCurrentCertificate(leaf); err != nil {
		return err
	}
	if len(leaf.IPAddresses) != 1 || !leaf.IPAddresses[0].Equal(ip) {
		return fmt.Errorf("服务端证书未绑定当前 IP %s", ip)
	}
	return nil
}

func validateCurrentCertificate(leaf *x509.Certificate) error {
	if len(leaf.IPAddresses) == 0 {
		return fmt.Errorf("服务端证书缺少 IP 绑定")
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
		return fmt.Errorf("服务端证书不在有效期内")
	}
	if err := leaf.VerifyHostname(leaf.IPAddresses[0].String()); err != nil {
		return fmt.Errorf("服务端证书信任范围无效：%w", err)
	}
	hasServerAuth := false
	for _, usage := range leaf.ExtKeyUsage {
		hasServerAuth = hasServerAuth || usage == x509.ExtKeyUsageServerAuth
	}
	if !hasServerAuth {
		return fmt.Errorf("服务端证书缺少服务端认证用途")
	}
	return nil
}

func validateClientIdentity(path, certificate, token string) error {
	raw, err := securefs.ReadPrivateFile(path, 64<<10)
	if err != nil {
		return err
	}
	var client clientIdentityFile
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&client); err != nil {
		return err
	}
	if client.SchemaVersion != identitySchemaVersion {
		return fmt.Errorf("客户端凭证版本不受支持：%d", client.SchemaVersion)
	}
	if client.Certificate != certificate || client.Token != token {
		return fmt.Errorf("客户端凭证内容与服务端不一致")
	}
	return nil
}

func validateToken(token string) error {
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil || len(decoded) < 32 {
		return fmt.Errorf("服务端 bearer token 无效")
	}
	return nil
}

func privateIdentityExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("凭证必须是普通文件且不能是符号链接：%s", path)
	}
	return true, nil
}

func identityIP(host string) (net.IP, error) {
	host = strings.TrimSpace(strings.TrimPrefix(strings.TrimSuffix(host, "]"), "["))
	if host == "" || strings.Contains(host, "://") || strings.Contains(host, ":") && net.ParseIP(host) == nil {
		return nil, fmt.Errorf("服务端身份必须绑定具体 IP：%q", host)
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() {
		return nil, fmt.Errorf("服务端身份必须绑定可用的具体 IP：%q", host)
	}
	return ip, nil
}
