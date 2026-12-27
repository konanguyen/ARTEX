package sandbox

import (
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Compatibility helpers inlined from internal/managementnet and
// internal/proxyguard so sandbox compiles without adding packages outside
// sandbox/.

var mgmtNetPrefixList = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("fd7a:115c:a1e0::/48"),
	netip.MustParsePrefix("64:ff9b::6440:0/106"), // NAT64 of 100.64.0.0/10
	netip.MustParsePrefix("2002:6440::/26"),      // 6to4 of 100.64.0.0/10
}

func mgmtNetPrefixes() []netip.Prefix { return slices.Clone(mgmtNetPrefixList) }

func mgmtNetContains(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	return slices.ContainsFunc(mgmtNetPrefixList, func(p netip.Prefix) bool { return p.Contains(addr) })
}

var mgmtNetTranslatedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("2002::/16"),
}

func mgmtNetTranslatedIPv4(addr netip.Addr) (netip.Addr, bool) {
	addr = addr.WithZone("")
	if !addr.IsValid() {
		return netip.Addr{}, false
	}
	if addr.Is4In6() {
		return addr.Unmap(), true
	}
	if !addr.Is6() {
		return netip.Addr{}, false
	}
	b := addr.As16()
	for _, p := range mgmtNetTranslatedPrefixes {
		if !p.Contains(addr) {
			continue
		}
		if p.Bits() == 96 {
			return netip.AddrFrom4([4]byte(b[12:16])), true
		}
		return netip.AddrFrom4([4]byte(b[2:6])), true
	}
	return netip.Addr{}, false
}

var mgmtNetMetadataAddrs = []netip.Addr{
	netip.MustParseAddr("100.100.100.200"),    // CGNAT metadata (Alibaba Cloud)
	netip.MustParseAddr("168.63.129.16"),      // Azure WireServer
	netip.MustParseAddr("169.254.169.254"),    // IMDS on link-local
	netip.MustParseAddr("fd00:ec2::254"),      // AWS IMDS over IPv6
	netip.MustParseAddr("fd00:ec2::23"),       // ECS task metadata / EKS Pod Identity over IPv6
	netip.MustParseAddr("fd20:ce::254"),       // GCP workload metadata server over IPv6
	netip.MustParseAddr("192.0.0.192"),        // Oracle Cloud Infrastructure Classic
	netip.MustParseAddr("fd00:c1::a9fe:a9fe"), // Oracle Cloud Infrastructure over IPv6
	netip.MustParseAddr("fd00:42::42"),        // Scaleway over IPv6
	netip.MustParseAddr("fd00:a9fe:a9fe::1"),  // Akamai (Linode) over IPv6
	netip.MustParseAddr("fd00:100::100:200"),  // reported for Alibaba Cloud over IPv6
}

var mgmtNetMetadataPrefixList = []netip.Prefix{
	netip.MustParsePrefix("fd00:ec2::/32"),
}

func mgmtNetMetadataEndpoints() []netip.Addr { return slices.Clone(mgmtNetMetadataAddrs) }

func mgmtNetMetadataPrefixes() []netip.Prefix { return slices.Clone(mgmtNetMetadataPrefixList) }

func mgmtNetIsMetadata(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	if !addr.IsValid() {
		return false
	}
	if v4, ok := mgmtNetTranslatedIPv4(addr); ok {
		addr = v4
	}
	return slices.Contains(mgmtNetMetadataAddrs, addr) ||
		slices.ContainsFunc(mgmtNetMetadataPrefixList, func(p netip.Prefix) bool { return p.Contains(addr) })
}

const mgmtNetLocalTTL = 30 * time.Second

type mgmtNetLocalAddrs struct {
	list func() ([]net.Addr, error)
	now  func() time.Time

	mu     sync.Mutex
	set    map[netip.Addr]struct{}
	read   time.Time
	loaded bool
}

var mgmtNetInterfaces = &mgmtNetLocalAddrs{list: net.InterfaceAddrs, now: time.Now}

func mgmtNetIsLocalInterface(addr netip.Addr) bool { return mgmtNetInterfaces.contains(addr) }

func (l *mgmtNetLocalAddrs) contains(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap().WithZone("")
	if v4, ok := mgmtNetTranslatedIPv4(addr); ok {
		addr = v4
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if now := l.now(); !l.loaded || now.Sub(l.read) >= mgmtNetLocalTTL {
		if list, err := l.list(); err == nil {
			l.read, l.loaded = now, true
			l.set = make(map[netip.Addr]struct{}, len(list))
			for _, a := range list {
				if p, err := netip.ParsePrefix(a.String()); err == nil {
					l.set[p.Addr().Unmap().WithZone("")] = struct{}{}
				}
			}
		}
	}
	if !l.loaded {
		return true
	}
	_, ok := l.set[addr]
	return ok
}

const (
	proxyGuardMaxOpen     = 1024
	proxyGuardIdleTimeout = 15 * time.Minute
)

func proxyGuardEchoMethod(method string) bool {
	return strings.EqualFold(method, http.MethodTrace) || strings.EqualFold(method, "TRACK")
}

var proxyGuardSeparators = strings.NewReplacer("_", "-", ".", "-")

func proxyGuardPlainName(name string) string {
	return proxyGuardSeparators.Replace(strings.ToLower(name))
}

func proxyGuardDropHeaders(h http.Header, plain ...string) {
	for name := range h {
		if slices.Contains(plain, proxyGuardPlainName(name)) {
			delete(h, name)
		}
	}
}

type proxyGuardSlots struct{ open atomic.Int64 }

func (s *proxyGuardSlots) Acquire(limit int) (release func(), ok bool) {
	if s.open.Add(1) > int64(limit) {
		s.open.Add(-1)
		return nil, false
	}
	var once sync.Once
	return func() { once.Do(func() { s.open.Add(-1) }) }, true
}

func (s *proxyGuardSlots) Open() int { return int(s.open.Load()) }

type proxyGuardIdle struct {
	after time.Duration
	timer *time.Timer
}

func proxyGuardWatchIdle(after time.Duration, expire func()) *proxyGuardIdle {
	return &proxyGuardIdle{after: after, timer: time.AfterFunc(after, expire)}
}

func (i *proxyGuardIdle) Stop() { i.timer.Stop() }

func (i *proxyGuardIdle) Reader(r io.Reader) io.Reader {
	return &proxyGuardActiveReader{r: r, idle: i}
}

type proxyGuardActiveReader struct {
	r    io.Reader
	idle *proxyGuardIdle
}

func (a *proxyGuardActiveReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 && a.idle.timer.Stop() {
		a.idle.timer.Reset(a.idle.after)
	}
	return n, err
}
