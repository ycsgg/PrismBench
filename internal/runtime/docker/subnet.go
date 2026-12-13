package docker

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
)

const (
	// DefaultSubnetPoolCIDR is a dedicated RFC1918 /14 pool (10.200.0.0 - 10.203.255.255)
	// carved into 16,384 compact /28 subnets (16 IPs each) so high-concurrency PrismBench
	// trials never exhaust Docker's small default /16 bridge pool.
	DefaultSubnetPoolCIDR = "10.200.0.0/14"
	DefaultSubnetPrefix   = 28
)

var (
	defaultPoolOnce sync.Once
	defaultPool     *SubnetPool
)

// DefaultSubnetPool returns the process-wide shared /28 subnet pool.
func DefaultSubnetPool() *SubnetPool {
	defaultPoolOnce.Do(func() {
		p, err := NewSubnetPool(DefaultSubnetPoolCIDR, DefaultSubnetPrefix)
		if err != nil {
			panic("invalid default subnet pool: " + err.Error())
		}
		defaultPool = p
	})
	return defaultPool
}

// SubnetPool allocates non-overlapping IPv4 CIDR blocks (e.g. /28) in a thread-safe manner
// and recycles them via an idempotent release callback.
type SubnetPool struct {
	mu     sync.Mutex
	base   uint32
	prefix int
	stride uint32
	total  int
	inUse  map[int]bool
	cursor int
}

// NewSubnetPool carves baseCIDR (e.g. "10.200.0.0/14") into subnets of length subnetPrefix (e.g. 28).
func NewSubnetPool(baseCIDR string, subnetPrefix int) (*SubnetPool, error) {
	_, ipNet, err := net.ParseCIDR(strings.TrimSpace(baseCIDR))
	if err != nil {
		return nil, fmt.Errorf("parse base CIDR %q: %w", baseCIDR, err)
	}
	ip4 := ipNet.IP.To4()
	if ip4 == nil {
		return nil, fmt.Errorf("base CIDR %q must be IPv4", baseCIDR)
	}
	baseOnes, bits := ipNet.Mask.Size()
	if bits != 32 || subnetPrefix <= baseOnes || subnetPrefix > 30 {
		return nil, fmt.Errorf("invalid subnet prefix /%d for base /%d", subnetPrefix, baseOnes)
	}

	shift := uint(subnetPrefix - baseOnes)
	if shift > 20 {
		return nil, fmt.Errorf("subnet pool too large (2^%d subnets)", shift)
	}
	total := 1 << shift
	stride := uint32(1) << uint(32-subnetPrefix)

	return &SubnetPool{
		base:   binary.BigEndian.Uint32(ip4),
		prefix: subnetPrefix,
		stride: stride,
		total:  total,
		inUse:  make(map[int]bool),
		cursor: rand.IntN(total),
	}, nil
}

// Allocate reserves the next available subnet CIDR and returns an idempotent release callback.
func (p *SubnetPool) Allocate() (string, func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(p.inUse) >= p.total {
		return "", nil, fmt.Errorf("subnet pool exhausted (%d/%d /%d subnets in use)", len(p.inUse), p.total, p.prefix)
	}

	idx := -1
	for i := 0; i < p.total; i++ {
		cand := (p.cursor + i) % p.total
		if !p.inUse[cand] {
			idx = cand
			break
		}
	}
	if idx < 0 {
		return "", nil, fmt.Errorf("subnet pool exhausted")
	}

	p.inUse[idx] = true
	p.cursor = (idx + 1) % p.total

	addr := p.base + uint32(idx)*p.stride
	var ip [4]byte
	binary.BigEndian.PutUint32(ip[:], addr)
	cidr := fmt.Sprintf("%d.%d.%d.%d/%d", ip[0], ip[1], ip[2], ip[3], p.prefix)

	var once sync.Once
	release := func() {
		once.Do(func() {
			p.mu.Lock()
			delete(p.inUse, idx)
			p.mu.Unlock()
		})
	}
	return cidr, release, nil
}

// InUseCount returns the number of currently allocated subnets.
func (p *SubnetPool) InUseCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.inUse)
}

// Capacity returns the total number of subnets in the pool.
func (p *SubnetPool) Capacity() int {
	return p.total
}

// SkipCIDRs advances the allocation cursor past any pool slots that overlap
// any IPv4 CIDR in liveCIDRs (for example, live Docker networks still running
// after a prismd hot-reload or created outside this SubnetPool). It returns
// the number of occupied slots matched within this pool.
func (p *SubnetPool) SkipCIDRs(liveCIDRs []string) int {
	if len(liveCIDRs) == 0 {
		return 0
	}
	poolStart := uint64(p.base)
	poolEnd := poolStart + uint64(p.total)*uint64(p.stride) - 1

	occupied := make(map[int]bool)
	for _, raw := range liveCIDRs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		_, ipNet, err := net.ParseCIDR(raw)
		if err != nil {
			continue
		}
		ip4 := ipNet.IP.To4()
		if ip4 == nil {
			continue
		}
		ones, bits := ipNet.Mask.Size()
		if bits != 32 {
			continue
		}
		netStart := uint64(binary.BigEndian.Uint32(ip4))
		netSize := uint64(1) << uint(32-ones)
		netEnd := netStart + netSize - 1

		// Clamp to this pool's IPv4 range.
		if netEnd < poolStart || netStart > poolEnd {
			continue
		}
		if netStart < poolStart {
			netStart = poolStart
		}
		if netEnd > poolEnd {
			netEnd = poolEnd
		}
		firstIdx := int((netStart - poolStart) / uint64(p.stride))
		lastIdx := int((netEnd - poolStart) / uint64(p.stride))
		for idx := firstIdx; idx <= lastIdx && idx < p.total; idx++ {
			occupied[idx] = true
		}
	}
	if len(occupied) == 0 {
		return 0
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	for i := 0; i < p.total; i++ {
		cand := (p.cursor + i) % p.total
		if !p.inUse[cand] && !occupied[cand] {
			p.cursor = cand
			break
		}
	}
	return len(occupied)
}

// IsSubnetOverlapError reports whether a Docker daemon error indicates an IPAM/subnet collision.
func IsSubnetOverlapError(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "pool overlaps") ||
		strings.Contains(lower, "already in use") ||
		strings.Contains(lower, "address pool") ||
		strings.Contains(lower, "overlap")
}
