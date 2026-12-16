package callapihttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

type observedBody struct {
	io.Reader
	reads  int
	closed bool
}

func (b *observedBody) Read(p []byte) (int, error) { b.reads++; return b.Reader.Read(p) }
func (b *observedBody) Close() error               { b.closed = true; return nil }

func TestAddressPolicyAndDial(t *testing.T) {
	t.Run("address families and special-purpose boundaries", func(t *testing.T) {
		for _, text := range []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "2001:4860:4860::8888", "2606:4700:4700::1111"} {
			if !AllowedAddress(netip.MustParseAddr(text)) {
				t.Errorf("blocked public %s", text)
			}
		}
		for _, text := range []string{"0.0.0.0", "127.0.0.1", "169.254.169.254", "192.168.1.1", "100.64.1.1", "::", "::1", "fc00::1", "fe80::1", "ff02::1", "64:ff9b::808:808", "::ffff:8.8.8.8", "2001:4860::1%eth0"} {
			if AllowedAddress(netip.MustParseAddr(text)) {
				t.Errorf("allowed private/special %s", text)
			}
		}
		if AllowedAddress(netip.Addr{}) {
			t.Fatal("invalid address allowed")
		}
		for _, prefix := range append(slices.Clone(blockedIPv4), blockedIPv6...) {
			first := prefix.Masked().Addr()
			lastBytes := first.As16()
			bits := prefix.Bits()
			if first.Is4() {
				bits += 96
			}
			for bit := bits; bit < 128; bit++ {
				lastBytes[bit/8] |= 1 << (7 - bit%8)
			}
			last := netip.AddrFrom16(lastBytes)
			if first.Is4() {
				last = last.Unmap()
			}
			if AllowedAddress(first) || AllowedAddress(last) {
				t.Errorf("prefix boundary allowed: %s", prefix)
			}
		}
	})
	t.Run("all candidates checked before dialing or reading", func(t *testing.T) {
		for _, mode := range []string{"private", "mixed", "empty", "lookup-error", "partial-error"} {
			c := New()
			c.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
				switch mode {
				case "private":
					return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
				case "mixed":
					return []netip.Addr{publicAddress, netip.MustParseAddr("127.0.0.1")}, nil
				case "lookup-error":
					return nil, errors.New("secret DNS diagnostic")
				case "partial-error":
					return []netip.Addr{publicAddress}, errors.New("secret partial lookup")
				default:
					return nil, nil
				}
			}
			var dials int
			c.dial = func(context.Context, string, string) (net.Conn, error) {
				dials++
				return nil, errors.New("unexpected dial")
			}
			body := &observedBody{Reader: strings.NewReader("secret")}
			r, _ := http.NewRequest("POST", testOrigin+"/", body)
			r.ContentLength = 6
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			result, err := c.Do(ctx, Request{Origin: testOrigin, HTTP: r})
			cancel()
			c.Close()
			code := constants.HTTPTransportFailed
			if mode == "private" || mode == "mixed" {
				code = constants.HTTPDestinationBlocked
			}
			requireCode(t, err, code)
			if dials != 0 || body.reads != 0 || !body.closed || result.RemoteOutcome != constants.CallAPIRemoteNotSent {
				t.Fatalf("%s: %+v body=%+v dials=%d", mode, result, body, dials)
			}
		}
	})
	t.Run("one lookup literal dialing and pre-send fallback", func(t *testing.T) {
		f := receiver(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
		var lookups atomic.Int64
		ipv6 := netip.MustParseAddr("2606:4700:4700::1111")
		f.client.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
			lookups.Add(1)
			return []netip.Addr{ipv6, publicAddress, publicAddress}, nil
		}
		original := f.client.dial
		var targets []string
		f.client.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			targets = append(targets, address)
			if strings.HasPrefix(address, "[") {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return original(ctx, network, address)
		}
		r, _ := http.NewRequest("GET", testOrigin+"/", nil)
		ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
		defer cancel()
		result, err := f.client.Do(ctx, Request{Origin: testOrigin, HTTP: r})
		if err != nil || result.ResponseText != "ok" || lookups.Load() != 1 ||
			!slices.Equal(targets, []string{"[2606:4700:4700::1111]:443", "8.8.8.8:443"}) || f.seen.Load() != 1 {
			t.Fatalf("%+v %v targets=%v lookups=%d", result, err, targets, lookups.Load())
		}
	})
	t.Run("all TCP candidates fail without HTTP or leaked errors", func(t *testing.T) {
		c := New()
		defer c.Close()
		c.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{publicAddress, netip.MustParseAddr("1.1.1.1")}, nil
		}
		var dials atomic.Int64
		c.dial = func(context.Context, string, string) (net.Conn, error) {
			dials.Add(1)
			return nil, errors.New("secret socket diagnostic")
		}
		result, err := send(t, c, "GET", testOrigin+"/", nil, nil)
		requireCode(t, err, constants.HTTPTransportFailed)
		if dials.Load() != 2 || result.RemoteOutcome != constants.CallAPIRemoteNotSent {
			t.Fatalf("%+v %v", result, err)
		}
	})
	t.Run("peer mismatch and DNS rebinding", func(t *testing.T) {
		f := receiver(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
		original := f.client.dial
		f.client.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := original(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return testPeer{Conn: conn, peer: &net.TCPAddr{IP: net.ParseIP("9.9.9.9"), Port: 443}}, nil
		}
		_, err := send(t, f.client, "GET", testOrigin+"/", nil, nil)
		requireCode(t, err, constants.HTTPDestinationBlocked)
		if f.seen.Load() != 0 {
			t.Fatal("request reached mismatched peer")
		}
		f.client.dial = original
		var lookups int
		f.client.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
			lookups++
			if lookups > 1 {
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			}
			return []netip.Addr{publicAddress}, nil
		}
		if _, err := send(t, f.client, "GET", testOrigin+"/", nil, nil); err != nil {
			t.Fatal(err)
		}
		_, err = send(t, f.client, "GET", testOrigin+"/", nil, nil)
		requireCode(t, err, constants.HTTPDestinationBlocked)
		if f.seen.Load() != 1 || lookups != 2 {
			t.Fatal("DNS rebinding or cached address")
		}
		plan, err := f.client.resolvePlan(t.Context(), "8.8.8.8", "443")
		if err != nil || len(plan.addresses) != 1 || lookups != 2 {
			t.Fatal("literal performed DNS")
		}
	})
}
