// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
)

func (s *suite) configureIngressTLS(t *testing.T, hosts []string) {
	t.Helper()
	certFile := os.Getenv("E2E_TLS_CERT_FILE")
	if certFile == "" {
		if os.Getenv("E2E_TLS_KEY_FILE") != "" {
			t.Fatal("E2E_TLS_KEY_FILE requires E2E_TLS_CERT_FILE")
		}
		s.generateIngressTLS(t, hosts)
		return
	}

	certificate, err := os.ReadFile(certFile)
	must(t, err)
	keyFile := option("E2E_TLS_KEY_FILE", certFile)
	key, err := os.ReadFile(keyFile)
	must(t, err)
	pair, err := tls.X509KeyPair(certificate, key)
	must(t, err)
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	must(t, err)
	for _, host := range hosts {
		must(t, leaf.VerifyHostname(host))
	}
	var chain []byte
	for _, der := range pair.Certificate {
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	if s.caFile == "" {
		anchor, err := x509.ParseCertificate(pair.Certificate[len(pair.Certificate)-1])
		must(t, err)
		if bytes.Equal(anchor.RawIssuer, anchor.RawSubject) &&
			anchor.CheckSignature(anchor.SignatureAlgorithm, anchor.RawTBSCertificate, anchor.Signature) == nil {
			s.storeIngressTrust(t, anchor.Raw)
		}
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	must(t, err)
	s.ingressTLS = map[string][]byte{
		v1.TLSCertKey:       chain,
		v1.TLSPrivateKeyKey: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	}
}

func (s *suite) generateIngressTLS(t *testing.T, hosts []string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "RHAF Portal E2E " + s.id},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(2 * time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		DNSNames:     hosts,
		NotBefore:    ca.NotBefore,
		NotAfter:     ca.NotAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	must(t, err)
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	must(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	must(t, err)
	s.storeIngressTrust(t, caDER)
	s.ingressTLS = map[string][]byte{
		v1.TLSCertKey:       pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		v1.TLSPrivateKeyKey: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	}
}

func (s *suite) storeIngressTrust(t *testing.T, der []byte) {
	t.Helper()
	s.caFile = filepath.Join(s.temp, "ingress-trust.crt")
	must(t, os.WriteFile(s.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
}

func (s *suite) ingressTLSSecret(t *testing.T, namespace string) string {
	t.Helper()
	if len(s.ingressTLS) == 0 {
		return ""
	}
	name := s.id + "-ingress-tls"
	s.input(t, &v1.Secret{Name: name, Namespace: namespace, Type: v1.SecretTypeTLS, Data: s.ingressTLS})
	return name
}
