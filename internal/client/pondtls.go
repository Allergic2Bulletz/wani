package client

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"fmt"

	"github.com/pion/ice/v4"
	"github.com/quic-go/quic-go"

	"github.com/Allergic2Bulletz/wani/internal/identity"
)

// These support the "member" pond auth mode: mutual TLS using each side's
// own persistent Ed25519 key, trusted on first use (no SPAKE2 — that's only
// needed the first time, over an invite code). Unlike DialQUIC/ListenQUIC,
// there's no shared secret here; identity comes entirely from pinning the
// peer's certificate public key against what's already known.

// verifyPeerCert parses the peer's leaf certificate out of rawCerts and
// checks its Ed25519 public key's fingerprint against matches.
func verifyPeerCert(rawCerts [][]byte, matches func(fingerprint string) bool) error {
	fingerprint, err := fingerprintFromRawCert(rawCerts)
	if err != nil {
		return err
	}
	if !matches(fingerprint) {
		return fmt.Errorf("unknown peer identity: %s", fingerprint)
	}
	return nil
}

func fingerprintFromRawCert(rawCerts [][]byte) (string, error) {
	if len(rawCerts) == 0 {
		return "", fmt.Errorf("no peer certificate presented")
	}
	cert, err := x509.ParseCertificate(rawCerts[0])
	if err != nil {
		return "", fmt.Errorf("parse peer certificate: %w", err)
	}
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return "", fmt.Errorf("peer certificate is not Ed25519")
	}
	return identity.FingerprintFromPublicKey(pub), nil
}

// PeerFingerprint returns the fingerprint of the certificate conn's peer
// presented during the TLS handshake.
func PeerFingerprint(conn *quic.Conn) (string, error) {
	state := conn.ConnectionState()
	var raw [][]byte
	for _, cert := range state.TLS.PeerCertificates {
		raw = append(raw, cert.Raw)
	}
	return fingerprintFromRawCert(raw)
}

// DialQUICMutualTLS establishes a QUIC connection as the controlling (member)
// peer over iceConn, presenting myCert and verifying the peer's certificate
// key matches expectedPeerFingerprint (pinned at join time, like an SSH
// known_hosts entry).
func DialQUICMutualTLS(ctx context.Context, iceConn *ice.Conn, myCert tls.Certificate, expectedPeerFingerprint string) (*quic.Conn, error) {
	pktConn := &icePacketConn{iceConn}
	tlsCfg := &tls.Config{
		Certificates:       []tls.Certificate{myCert},
		InsecureSkipVerify: true, //nolint:gosec // we verify the peer's key ourselves, below
		NextProtos:         []string{quicNextProto},
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			return verifyPeerCert(rawCerts, func(fp string) bool { return fp == expectedPeerFingerprint })
		},
	}
	conn, err := quic.Dial(ctx, pktConn, iceConn.RemoteAddr(), tlsCfg, quicConfig)
	if err != nil {
		return nil, fmt.Errorf("quic.DialQUICMutualTLS: %w", err)
	}
	return conn, nil
}

// ListenQUICMutualTLS establishes a QUIC connection as the controlled (pond)
// peer over iceConn, requiring a client certificate and verifying it against
// isKnownMember.
func ListenQUICMutualTLS(ctx context.Context, iceConn *ice.Conn, myCert tls.Certificate, isKnownMember func(fingerprint string) bool) (*quic.Conn, error) {
	pktConn := &icePacketConn{iceConn}
	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{myCert},
		ClientAuth:   tls.RequireAnyClientCert,
		NextProtos:   []string{quicNextProto},
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			return verifyPeerCert(rawCerts, isKnownMember)
		},
	}
	listener, err := quic.Listen(pktConn, tlsCfg, quicConfig)
	if err != nil {
		return nil, fmt.Errorf("quic.ListenQUICMutualTLS: Listen: %w", err)
	}
	defer listener.Close()

	conn, err := listener.Accept(ctx)
	if err != nil {
		return nil, fmt.Errorf("quic.ListenQUICMutualTLS: Accept: %w", err)
	}
	return conn, nil
}
