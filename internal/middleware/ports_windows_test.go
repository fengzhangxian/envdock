package middleware

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"slices"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestListenersForPIDsLoopback(t *testing.T) {
	pid := uint32(os.Getpid())
	for _, fixture := range []struct{ network, host string }{
		{"tcp4", "127.0.0.1"}, {"udp4", "127.0.0.1"},
		{"tcp6", "::1"}, {"udp6", "::1"},
	} {
		t.Run(fixture.network, func(t *testing.T) {
			address := net.JoinHostPort(fixture.host, "0")
			protocol := fixture.network[:3]
			var port int
			var clientPort int
			if protocol == "tcp" {
				ln, err := net.Listen(fixture.network, address)
				checkLoopbackBind(t, fixture.network, err)
				t.Cleanup(func() { _ = ln.Close() })
				port = ln.Addr().(*net.TCPAddr).Port
				client, err := net.Dial(fixture.network, ln.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = client.Close() })
				clientPort = client.LocalAddr().(*net.TCPAddr).Port
			} else {
				conn, err := net.ListenPacket(fixture.network, address)
				checkLoopbackBind(t, fixture.network, err)
				t.Cleanup(func() { _ = conn.Close() })
				port = conn.LocalAddr().(*net.UDPAddr).Port
			}

			got, err := listenersForPIDs(context.Background(), []uint32{pid, pid})
			if err != nil {
				t.Fatal(err)
			}
			want := Listener{Protocol: protocol, Address: fixture.host, Port: port, PID: pid}
			matches := 0
			for _, listener := range got {
				if listener.PID != pid {
					t.Errorf("unexpected process listener: %+v", listener)
				}
				if listener == want {
					matches++
				}
			}
			if matches != 1 {
				t.Errorf("found %d instances of %+v in %+v", matches, want, got)
			}
			if clientPort != 0 && slices.Contains(got, Listener{Protocol: "tcp", Address: fixture.host, Port: clientPort, PID: pid}) {
				t.Errorf("TCP client port %d was reported as listening", clientPort)
			}
		})
	}
}

func checkLoopbackBind(t *testing.T, network string, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if network[3] == '6' && (errors.Is(err, windows.WSAEAFNOSUPPORT) || errors.Is(err, windows.WSAEADDRNOTAVAIL) || errors.Is(err, syscall.EAFNOSUPPORT)) {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	t.Fatal(err)
}

func TestListenersForPIDsEmptyAndCanceled(t *testing.T) {
	got, err := listenersForPIDs(context.Background(), []uint32{0})
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("no valid PIDs: got (%v, %v), want empty slice and nil error", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := listenersForPIDs(ctx, []uint32{uint32(os.Getpid())}); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestAppendListenerTableIPv6ScopeAndBounds(t *testing.T) {
	// MIB_UDP6TABLE_OWNER_PID with two rows. The first belongs to a different PID.
	const pid = 1 << 24
	var table [4 + 2*28]byte
	binary.LittleEndian.PutUint32(table[:4], 2)
	row := table[4+28:]
	row[0], row[1], row[15] = 0xfe, 0x80, 1 // fe80::1
	binary.LittleEndian.PutUint32(row[16:20], 513)
	binary.BigEndian.PutUint16(row[20:22], 0xabcd)
	row[22], row[23] = 0xff, 0xff // upper half of the port DWORD is ignored
	binary.LittleEndian.PutUint32(row[24:28], pid)

	layout := listenerTableLayouts[3]
	owners := map[uint32]struct{}{pid: {}}
	got, err := appendListenerTable(nil, table[:], layout, owners)
	want := []Listener{{Protocol: "udp", Address: "fe80::1%513", Port: 0xabcd, PID: pid}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got (%v, %v), want (%v, nil)", got, err, want)
	}
	for _, truncated := range [][]byte{table[:3], table[:len(table)-1]} {
		if _, err := appendListenerTable(nil, truncated, layout, owners); err == nil {
			t.Fatalf("accepted truncated table with %d bytes", len(truncated))
		}
	}
}
