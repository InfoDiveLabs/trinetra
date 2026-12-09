// Command fakeproxmox serves a fake Proxmox VE (default :8006) and Proxmox Backup Server (default :8007) API for live checks.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"flag"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/InfoDiveLabs/trinetra/plugins/proxmox/internal/fakeproxmox"
)

func selfSigned() (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fakeproxmox"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost", "fakeproxmox"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	cert, err := tls.X509KeyPair(certPEM, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}))
	return cert, certPEM, err
}

func main() {
	pveAddr := flag.String("pve", ":8006", "PVE listen address")
	pbsAddr := flag.String("pbs", ":8007", "PBS listen address")
	useTLS := flag.Bool("tls", true, "serve HTTPS with a generated self-signed certificate")
	caOut := flag.String("ca-out", "", "write the certificate PEM to this file")
	noAudit := flag.Bool("pbs-no-system-audit", false, "PBS token lacks Sys.Audit on /system/tasks and sees only its own tasks")
	flag.Parse()

	d := fakeproxmox.DefaultData(time.Now())
	pve := fakeproxmox.NewPVE(d, fakeproxmox.Options{})
	pbs := fakeproxmox.NewPBS(d, fakeproxmox.Options{NoSystemAudit: *noAudit})

	var cfg *tls.Config
	if *useTLS {
		cert, pemBytes, err := selfSigned()
		if err != nil {
			log.Fatal(err)
		}
		cfg = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
		if *caOut != "" {
			if err := os.WriteFile(*caOut, pemBytes, 0o644); err != nil {
				log.Fatal(err)
			}
		}
	}
	serve := func(name, addr string, h http.Handler) {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			log.Fatal(err)
		}
		if cfg != nil {
			ln = tls.NewListener(ln, cfg)
		}
		log.Printf("%s listening on %s", name, ln.Addr())
		go func() { log.Fatal(http.Serve(ln, h)) }()
	}
	serve("pve", *pveAddr, pve)
	serve("pbs", *pbsAddr, pbs)
	log.Printf("pve token %s secret %s; pbs token %s secret %s", fakeproxmox.PVETokenID, fakeproxmox.PVESecret, fakeproxmox.PBSTokenID, fakeproxmox.PBSSecret)
	select {}
}
