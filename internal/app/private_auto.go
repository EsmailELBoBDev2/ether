package app

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"time"

	"github.com/braedonsaunders/ether/internal/clusterconfig"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/nodewire"
	"github.com/braedonsaunders/ether/internal/store"
)

const clusterPrivateCASealName = "cluster_private_ca"

func init() {
	store.Register("cluster_private_ca", 1, `CREATE TABLE cluster_private_ca (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  cert_pem TEXT NOT NULL,
  sealed_key TEXT NOT NULL,
  created_at INTEGER NOT NULL
);`)
}

type clusterCASealer interface {
	Seal(name string, plain []byte) (string, error)
	Unseal(name, sealed string) ([]byte, error)
}

// loadOrCreateClusterCA loads the cluster's sealed Ed25519 private CA from the
// shared database, creating and inserting it atomically if absent so concurrent
// booting nodes converge on the exact same CA root and signing key.
func loadOrCreateClusterCA(ctx context.Context, db *sql.DB, sealer clusterCASealer) ([]byte, ed25519.PrivateKey, error) {
	if db == nil || sealer == nil {
		return nil, nil, nodewire.ErrInvalid
	}
	certPEM, caKey, err := readClusterCA(ctx, db, sealer)
	if err == nil {
		return certPEM, caKey, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("cluster ca keygen: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, fmt.Errorf("cluster ca serial: %w", err)
	}
	serial.Add(serial, big.NewInt(1))

	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "ether-cluster-private-ca"},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		return nil, nil, fmt.Errorf("cluster ca cert: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, nil, fmt.Errorf("cluster ca marshal key: %w", err)
	}
	newCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	newKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})

	sealedKey, err := sealer.Seal(clusterPrivateCASealName, newKeyPEM)
	if err != nil {
		return nil, nil, fmt.Errorf("cluster ca seal key: %w", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO cluster_private_ca(id, cert_pem, sealed_key, created_at) VALUES(1, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
		string(newCertPEM), sealedKey, now.Unix(),
	); err != nil {
		return nil, nil, fmt.Errorf("cluster ca store: %w", err)
	}
	return readClusterCA(ctx, db, sealer)
}

func readClusterCA(ctx context.Context, db *sql.DB, sealer clusterCASealer) ([]byte, ed25519.PrivateKey, error) {
	var certPEMStr, sealedKey string
	if err := db.QueryRowContext(ctx, `SELECT cert_pem, sealed_key FROM cluster_private_ca WHERE id = 1`).Scan(&certPEMStr, &sealedKey); err != nil {
		return nil, nil, err
	}
	keyPEM, err := sealer.Unseal(clusterPrivateCASealName, sealedKey)
	if err != nil {
		return nil, nil, fmt.Errorf("cluster ca unseal key: %w", err)
	}
	cb, _ := pem.Decode([]byte(certPEMStr))
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || cb.Type != "CERTIFICATE" || kb == nil || kb.Type != "PRIVATE KEY" {
		return nil, nil, nodewire.ErrInvalid
	}
	caCert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil || !caCert.IsCA {
		return nil, nil, nodewire.ErrInvalid
	}
	parsed, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, nodewire.ErrInvalid
	}
	signer, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, nil, nodewire.ErrInvalid
	}
	pub, ok := caCert.PublicKey.(ed25519.PublicKey)
	if !ok || !pub.Equal(signer.Public()) {
		return nil, nil, nodewire.ErrInvalid
	}
	return []byte(certPEMStr), signer, nil
}

// issueAutoPrivateSnapshot issues a short-lived (12h) Ed25519 mTLS snapshot
// signed by the cluster-internal sealed CA stored in cluster_private_ca.
func issueAutoPrivateSnapshot(ctx context.Context, db *sql.DB, sealer clusterCASealer, self nodewire.Identity, hosts []string, clockSkew time.Duration) (*nodewire.Snapshot, error) {
	caPEM, caKey, err := loadOrCreateClusterCA(ctx, db, sealer)
	if err != nil {
		return nil, err
	}
	cb, _ := pem.Decode(caPEM)
	if cb == nil || cb.Type != "CERTIFICATE" {
		return nil, nodewire.ErrInvalid
	}
	return issueLeafWithCA(cb.Bytes, caKey, caPEM, self, hosts, clockSkew)
}

// pickPrivateHost chooses the hostname or IP advertised for the auto-managed
// private mTLS listener. An explicit valid server.internalAddress host wins;
// otherwise a non-loopback private/LAN IPv4 address is selected, falling back
// to 127.0.0.1.
func pickPrivateHost(cfg config.Config) string {
	if cfg.Server.InternalAddress != "" {
		if u, err := url.Parse(cfg.Server.InternalAddress); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	if ip := pickLocalPrivateIPv4(); ip != "" {
		return ip
	}
	return "127.0.0.1"
}

func pickLocalPrivateIPv4() string {
	var addrs []net.Addr
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			if ifAddrs, err := iface.Addrs(); err == nil {
				addrs = append(addrs, ifAddrs...)
			}
		}
	}
	if len(addrs) == 0 {
		var err error
		addrs, err = net.InterfaceAddrs()
		if err != nil {
			return ""
		}
	}
	return selectBestPrivateIPv4(addrs)
}

func selectBestPrivateIPv4(addrs []net.Addr) string {
	bestRank := 0
	bestIP := ""
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		v4 := ip.To4()
		if v4 == nil || v4.IsLoopback() || v4.IsUnspecified() || v4.IsMulticast() {
			continue
		}
		rank := privateIPv4Rank(v4)
		if rank > bestRank {
			bestRank = rank
			bestIP = v4.String()
		}
	}
	return bestIP
}

func privateIPv4Rank(v4 net.IP) int {
	// Prefer RFC1918 LAN addresses first, then Tailscale/CGNAT (100.64.0.0/10),
	// then link-local (169.254.0.0/16), then any other global unicast IPv4.
	switch {
	case v4[0] == 10,
		v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31,
		v4[0] == 192 && v4[1] == 168:
		return 4
	case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127:
		return 3
	case v4[0] == 169 && v4[1] == 254:
		return 2
	case v4.IsGlobalUnicast():
		return 1
	default:
		return 0
	}
}

// prepareAutoPrivateRuntime bootstraps an auto-managed private mTLS runtime for
// standard PostgreSQL full-server cluster nodes (without ETHER_DEPLOYMENT_FILE)
// so they can offload video transcodes to opted-in peer nodes automatically.
// Best-effort and strictly non-fatal: any error logs a warning and leaves
// a.deployment nil so normal local serving continues unaffected.
func (a *App) prepareAutoPrivateRuntime(ctx context.Context) {
	if a.deployment != nil || !a.clustered() || a.cfg == nil || a.db == nil || a.cluster == nil {
		return
	}
	cfg := a.cfg.Read()
	if !cfg.Server.NodeRoles.FullServer() {
		return
	}
	host := pickPrivateHost(cfg)
	listenAddr := ":0"
	internalAddr := "https://" + net.JoinHostPort(host, "0")
	if cfg.Server.InternalAddress != "" {
		if u, err := url.Parse(cfg.Server.InternalAddress); err == nil && u.Hostname() != "" {
			host = u.Hostname()
			if port := u.Port(); port != "" {
				listenAddr = net.JoinHostPort("", port)
				internalAddr = "https://" + net.JoinHostPort(host, port)
			} else {
				internalAddr = "https://" + net.JoinHostPort(host, "0")
			}
		}
	}
	if ctx.Err() != nil {
		if a.log != nil {
			a.log.Warn("auto private runtime skipped: startup context canceled", "err", ctx.Err())
		}
		return
	}
	a.deployment = &deploymentRuntime{
		autoManaged: true,
		settings: clusterconfig.Deployment{
			Roles:                     config.NodeRoles{config.RoleServer, config.RoleSource, config.RoleTranscode, config.RoleDelivery, config.RoleBackground},
			PrivateListen:             listenAddr,
			InternalAddress:           internalAddr,
			Capacity:                  64,
			LedgerCapacity:            1024,
			DrainSeconds:              5,
			ClockSkewMillis:           2000,
			ClockBoundKnown:           true,
			EncoderRPCDeadlineMillis:  3000,
			EncoderFailureGraceMillis: 3000,
			EncoderSegmentWaitMillis:  15000,
		},
		errors:        make(chan error, 3),
		reconcileWake: make(chan struct{}, 1),
	}
}

// privateInternalAddress returns the live bound internal mTLS address for
// auto-managed private runtimes, or empty when nothing is bound so
// cluster.Local falls back to the immutable boot-time InternalAddress snapshot.
func (a *App) privateInternalAddress() string {
	if p := a.deployment; p != nil {
		if addr := p.getBoundInternalAddr(); addr != "" {
			return addr
		}
	}
	return ""
}

func (a *App) issueAutoSnapshot(ctx context.Context) (*nodewire.Snapshot, error) {
	p := a.deployment
	if p == nil || a.cluster == nil || a.cfg == nil || a.db == nil {
		return nil, nodewire.ErrInvalid
	}
	n := a.cluster.Self()
	self := nodewire.Identity{
		Cluster: a.cfg.Get().Server.MachineIdentifier,
		NodeID:  n.ID,
		Boot:    n.Incarnation,
	}
	host := ""
	if addr := p.getBoundInternalAddr(); addr != "" {
		if u, err := url.Parse(addr); err == nil {
			host = u.Hostname()
		}
	}
	if host == "" && p.settings.InternalAddress != "" {
		if u, err := url.Parse(p.settings.InternalAddress); err == nil {
			host = u.Hostname()
		}
	}
	if host == "" {
		host = pickPrivateHost(a.cfg.Read())
	}
	return issueAutoPrivateSnapshot(ctx, a.db, a.cfg, self, []string{host}, time.Duration(p.settings.ClockSkewMillis)*time.Millisecond)
}
