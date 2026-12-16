package plugins

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/egress"
	"github.com/braedonsaunders/ether/internal/safefetch"
)

const (
	maxTCPSockets      = 8
	maxTCPChunk        = 32 << 10
	maxTCPBytes        = 2 << 20
	maxTCPLifetime     = 20 * time.Second
	maxTCPIO           = 5 * time.Second
	tcpPermissionLabel = "This plugin can connect to servers you list"
)

var (
	errTCPArgument   = errors.New("invalid TCP arguments")
	errTCPConnection = errors.New("server connection failed")
	errTCPLimit      = errors.New("server connection limit reached")
)

type tcpScopeKey struct{}
type tcpScope struct {
	ctx     context.Context
	mu      sync.Mutex
	next    int
	sockets map[int]*tcpSocket
}
type tcpSocket struct {
	conn                      net.Conn
	close                     func()
	address                   string
	ip                        netip.Addr
	tlsConfig                 *tls.Config
	encrypted                 bool
	expires                   time.Time
	readTimeout, writeTimeout time.Duration
	remaining                 int
}

func tcpAddress(raw string) string {
	norm, err := NormalizeOperatorHost(raw)
	if err != nil {
		return ""
	}
	host, port, err := net.SplitHostPort(norm)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || n == 0 {
		return ""
	}
	return net.JoinHostPort(host, strconv.FormatUint(n, 10))
}

func declaresOperatorTCP(man Manifest) bool {
	return man.Ether != nil && man.Ether.Permissions.TCP != nil &&
		slices.Contains(man.Ether.Permissions.TCP.Destinations, OperatorNetworkEntry)
}

func operatorTCPApproved(g Grants, address string) bool {
	return slices.ContainsFunc(g.OperatorHosts, func(raw string) bool { return tcpAddress(raw) == address })
}

func tcpPermissionLines(p *TCPPermission) []string {
	if p == nil {
		return nil
	}
	var lines []string
	for _, target := range p.Destinations {
		if target == OperatorNetworkEntry {
			lines = append(lines, tcpPermissionLabel)
		} else {
			lines = append(lines, "Connects to "+target)
		}
	}
	return lines
}

func tcpPermissionIncreased(old, next *TCPPermission) bool {
	if next == nil {
		return false
	}
	if old == nil || old.CASetting != next.CASetting || old.InsecureSetting != next.InsecureSetting {
		return true
	}
	for _, target := range next.Destinations {
		if !slices.Contains(old.Destinations, target) {
			return true
		}
	}
	return false
}

func (h *host) tcpAccess(ctx context.Context, address string) (*TCPPermission, bool, error) {
	r, g, err := h.record(ctx)
	if err != nil {
		return nil, false, err
	}
	if r.Shadow || !h.m.effectiveRecord(r).Enabled || r.Manifest.Ether == nil ||
		r.Manifest.RuntimeKind() != "hosted" || g.revoked("network") || g.revoked("tcp") {
		return nil, false, ErrPermissionDenied
	}
	p := r.Manifest.Ether.Permissions.TCP
	if p == nil || address == "" {
		return nil, false, ErrPermissionDenied
	}
	host, _, _ := net.SplitHostPort(address)
	if h.m.CheckIndexerNetwork(host) != nil {
		return nil, false, ErrPermissionDenied
	}
	explicit := declaresOperatorTCP(r.Manifest) && operatorTCPApproved(g, address)
	if explicit || slices.ContainsFunc(p.Destinations, func(raw string) bool { return tcpAddress(raw) == address }) {
		return p, explicit, nil
	}
	if declaresOperatorTCP(r.Manifest) {
		h.m.noteBlockedOperatorHost(ctx, h.plugin, address)
	}
	return nil, false, ErrPermissionDenied
}

func (h *host) reserveTCPSocket() (func(), bool) {
	m := h.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tcpConnections[h.plugin] >= maxTCPSockets {
		return nil, false
	}
	if m.tcpConnections == nil {
		m.tcpConnections = make(map[string]int)
	}
	m.tcpConnections[h.plugin]++
	return func() {
		m.mu.Lock()
		m.tcpConnections[h.plugin]--
		if m.tcpConnections[h.plugin] == 0 {
			delete(m.tcpConnections, h.plugin)
		}
		m.mu.Unlock()
	}, true
}

func (h *host) dialTCP(ctx context.Context, scope *tcpScope, address string, implicitTLS bool) (any, error) {
	p, explicit, err := h.tcpAccess(ctx, address)
	if err != nil {
		return nil, err
	}
	release, ok := h.reserveTCPSocket()
	if !ok {
		return nil, errTCPLimit
	}
	dialCtx, cancel := context.WithTimeout(ctx, maxTCPIO)
	defer cancel()
	conn, ip, cfg, err := h.openTCP(dialCtx, p, address, explicit)
	if err != nil {
		release()
		return nil, err
	}
	var once sync.Once
	closeSocket := func() { once.Do(func() { _ = conn.Close(); release() }) }
	life, end := context.WithTimeout(scope.ctx, maxTCPLifetime)
	stop := context.AfterFunc(life, closeSocket)
	s := &tcpSocket{
		conn: conn, address: address, ip: ip, tlsConfig: cfg, remaining: maxTCPBytes,
		readTimeout: maxTCPIO, writeTimeout: maxTCPIO,
		close: func() { stop(); end(); closeSocket() },
	}
	s.expires, _ = life.Deadline()
	if implicitTLS {
		if err := s.startTLS(dialCtx); err != nil {
			s.close()
			return nil, err
		}
	}
	if dialCtx.Err() != nil || life.Err() != nil {
		s.close()
		return nil, errTCPConnection
	}
	scope.next++
	scope.sockets[scope.next] = s
	return scope.next, nil
}

func (h *host) openTCP(ctx context.Context, p *TCPPermission, address string, explicit bool) (net.Conn, netip.Addr, *tls.Config, error) {
	host, port, _ := net.SplitHostPort(address)
	cfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if p.CASetting != "" || p.InsecureSetting != "" {
		row, err := h.m.store.requestSettings(ctx, h.plugin)
		if err != nil {
			return nil, netip.Addr{}, nil, errTCPConnection
		}
		if p.InsecureSetting != "" {
			cfg.InsecureSkipVerify, _ = row.Settings[p.InsecureSetting].(bool)
		}
		if pem, _ := row.Settings[p.CASetting].(string); p.CASetting != "" && strings.TrimSpace(pem) != "" {
			if len(pem) > 64<<10 {
				return nil, netip.Addr{}, nil, errTCPArgument
			}
			cfg.RootCAs, err = x509.SystemCertPool()
			if err != nil || !cfg.RootCAs.AppendCertsFromPEM([]byte(pem)) {
				return nil, netip.Addr{}, nil, errTCPArgument
			}
		}
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, netip.Addr{}, nil, errTCPConnection
	}
	literal, literalErr := netip.ParseAddr(host)
	for _, ip := range ips {
		ip = ip.Unmap()
		exact := explicit && literalErr == nil && literal.Unmap() == ip
		if !safefetch.PluginTCPIPAllowed(ip, exact, IsLocalNetworkHost(host)) ||
			h.m.CheckIndexerNetwork(ip.String()) != nil {
			return nil, netip.Addr{}, nil, ErrPermissionDenied
		}
	}
	for _, ip := range ips {
		ip = ip.Unmap()
		pinned := net.JoinHostPort(ip.String(), port)
		conn, err := egress.DialPluginTCP(ctx, address, pinned)
		if err == nil {
			h.m.store.addLog(ctx, h.plugin, "info: Connected to "+address)
			return conn, ip, cfg, nil
		}
	}
	return nil, netip.Addr{}, nil, errTCPConnection
}

func (s *tcpSocket) startTLS(ctx context.Context) error {
	if s.encrypted {
		return errTCPArgument
	}
	c := tls.Client(s.conn, s.tlsConfig)
	if err := c.HandshakeContext(ctx); err != nil {
		s.close()
		return errTCPConnection
	}
	s.conn, s.encrypted = c, true
	return nil
}

func tcpArg[T any](args []json.RawMessage, index int) (T, bool) {
	var value T
	ok := index < len(args) && string(args[index]) != "null" && json.Unmarshal(args[index], &value) == nil
	return value, ok
}

func (h *host) callTCP(ctx context.Context, scope *tcpScope, name string, args []json.RawMessage) (any, error) {
	if err := h.rejectReadOnlyTool(ctx, "connect to a server"); err != nil {
		return nil, err
	}
	scope.mu.Lock()
	defer scope.mu.Unlock()
	if ctx.Err() != nil || scope.ctx.Err() != nil {
		return nil, errTCPConnection
	}
	if name == "tcp.dial" {
		address, ok := tcpArg[string](args, 0)
		implicitTLS, valid := tcpArg[bool](args, 1)
		if !ok || !valid || tcpAddress(address) == "" {
			return nil, errTCPArgument
		}
		return h.dialTCP(ctx, scope, tcpAddress(address), implicitTLS)
	}
	id, ok := tcpArg[int](args, 0)
	s := scope.sockets[id]
	if !ok || s == nil {
		return nil, errTCPArgument
	}
	drop := func() {
		delete(scope.sockets, id)
		s.close()
	}
	if name == "tcp.close" {
		drop()
		return nil, nil
	}
	_, explicit, err := h.tcpAccess(ctx, s.address)
	host, _, _ := net.SplitHostPort(s.address)
	literal, _ := netip.ParseAddr(host)
	if err != nil || !safefetch.PluginTCPIPAllowed(s.ip, explicit && literal.Unmap() == s.ip, IsLocalNetworkHost(host)) {
		drop()
		return nil, ErrPermissionDenied
	}
	deadline, _ := ctx.Deadline()
	now := time.Now()
	_ = s.conn.SetReadDeadline(earliestTCPDeadline(now.Add(s.readTimeout), s.expires, deadline))
	_ = s.conn.SetWriteDeadline(earliestTCPDeadline(now.Add(s.writeTimeout), s.expires, deadline))
	switch name {
	case "tcp.startTLS":
		return nil, s.startTLS(ctx)
	case "tcp.deadlines":
		readMs, readOK := tcpArg[int](args, 1)
		writeMs, writeOK := tcpArg[int](args, 2)
		if !readOK || !writeOK || readMs < 1 || writeMs < 1 || readMs > int(maxTCPIO.Milliseconds()) || writeMs > int(maxTCPIO.Milliseconds()) {
			return nil, errTCPArgument
		}
		s.readTimeout = time.Duration(readMs) * time.Millisecond
		s.writeTimeout = time.Duration(writeMs) * time.Millisecond
		return nil, nil
	case "tcp.read":
		size, ok := tcpArg[int](args, 1)
		if !ok || size < 1 || size > maxTCPChunk {
			return nil, errTCPArgument
		}
		if s.remaining == 0 {
			drop()
			return nil, errTCPLimit
		}
		buf := make([]byte, min(size, s.remaining))
		n, err := s.conn.Read(buf)
		s.remaining -= n
		if err != nil && !errors.Is(err, io.EOF) {
			drop()
			return nil, errTCPConnection
		}
		return base64.StdEncoding.EncodeToString(buf[:n]), nil
	case "tcp.write":
		body, ok := tcpArg[string](args, 1)
		if !ok || len(body) > base64.StdEncoding.EncodedLen(maxTCPChunk) {
			return nil, errTCPArgument
		}
		buf, err := base64.StdEncoding.DecodeString(body)
		if err != nil || len(buf) > maxTCPChunk {
			return nil, errTCPArgument
		}
		if len(buf) > s.remaining {
			drop()
			return nil, errTCPLimit
		}
		n, err := s.conn.Write(buf)
		s.remaining -= n
		if err != nil || n != len(buf) {
			drop()
			return nil, errTCPConnection
		}
		return n, nil
	default:
		return nil, errTCPArgument
	}
}

func earliestTCPDeadline(a, b, c time.Time) time.Time {
	if b.Before(a) {
		a = b
	}
	if !c.IsZero() && c.Before(a) {
		a = c
	}
	return a
}
