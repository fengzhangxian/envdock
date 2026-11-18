package middleware

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Listener is a TCP listening socket or a UDP binding owned by a process.
type Listener struct {
	Protocol string `json:"protocol"`
	Address  string `json:"address"`
	Port     int    `json:"port"`
	PID      uint32 `json:"pid"`
}

const (
	tcpTableOwnerPIDListener = 3
	udpTableOwnerPID         = 1
)

var (
	listenerIPHelper    = windows.NewLazySystemDLL("iphlpapi.dll")
	getExtendedTCPTable = listenerIPHelper.NewProc("GetExtendedTcpTable")
	getExtendedUDPTable = listenerIPHelper.NewProc("GetExtendedUdpTable")
)

type listenerTableLayout struct {
	procedure                          *windows.LazyProc
	protocol                           string
	family, class                      uintptr
	rowSize, addressOffset, portOffset int
}

// MIB_*ROW_OWNER_PID layouts. Each field is a DWORD or an address byte array;
// the PID is the last DWORD in every row.
var listenerTableLayouts = [...]listenerTableLayout{
	{getExtendedTCPTable, "tcp", windows.AF_INET, tcpTableOwnerPIDListener, 24, 4, 8},
	{getExtendedTCPTable, "tcp", windows.AF_INET6, tcpTableOwnerPIDListener, 56, 0, 20},
	{getExtendedUDPTable, "udp", windows.AF_INET, udpTableOwnerPID, 12, 0, 4},
	{getExtendedUDPTable, "udp", windows.AF_INET6, udpTableOwnerPID, 28, 0, 20},
}

func listenersForPIDs(ctx context.Context, pids []uint32) ([]Listener, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	listeners := make([]Listener, 0)
	owners := make(map[uint32]struct{}, len(pids))
	for _, pid := range pids {
		if pid != 0 {
			owners[pid] = struct{}{}
		}
	}
	if len(owners) == 0 {
		return listeners, nil
	}

	var tableErr error
	for _, layout := range listenerTableLayouts {
		data, err := readListenerTable(ctx, layout)
		if err == nil {
			listeners, err = appendListenerTable(listeners, data, layout, owners)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			tableErr = errors.Join(tableErr, fmt.Errorf("%s (address family %d): %w", layout.procedure.Name, layout.family, err))
		}
	}
	sort.Slice(listeners, func(i, j int) bool {
		a, b := listeners[i], listeners[j]
		switch {
		case a.Protocol != b.Protocol:
			return a.Protocol < b.Protocol
		case a.Port != b.Port:
			return a.Port < b.Port
		case a.Address != b.Address:
			return a.Address < b.Address
		default:
			return a.PID < b.PID
		}
	})
	return listeners, tableErr
}

func readListenerTable(ctx context.Context, layout listenerTableLayout) ([]byte, error) {
	if err := layout.procedure.Find(); err != nil {
		return nil, err
	}
	var data []byte
	var size uint32
	// The table can grow after the initial size query. Bound retries so a
	// changing table cannot block status collection indefinitely.
	for attempt := 0; attempt < 4; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		status, _, _ := layout.procedure.Call(uintptr(unsafe.Pointer(unsafe.SliceData(data))), uintptr(unsafe.Pointer(&size)),
			0, layout.family, layout.class, 0)
		switch windows.Errno(status) {
		case 0:
			return data, nil
		case windows.ERROR_INSUFFICIENT_BUFFER:
			if uint64(size) > uint64(^uint(0)>>1) || size <= uint32(len(data)) {
				return nil, fmt.Errorf("invalid table buffer size %d", size)
			}
			data = make([]byte, size)
		default:
			return nil, windows.Errno(status)
		}
	}
	return nil, windows.ERROR_INSUFFICIENT_BUFFER
}

func appendListenerTable(dst []Listener, data []byte, layout listenerTableLayout, owners map[uint32]struct{}) ([]Listener, error) {
	if len(data) < 4 {
		return nil, fmt.Errorf("missing table header")
	}
	count := binary.LittleEndian.Uint32(data[:4])
	data = data[4:]
	if uint64(count) > uint64(len(data)/layout.rowSize) {
		return nil, fmt.Errorf("truncated table (%d rows in %d bytes)", count, len(data))
	}
	for i := 0; i < int(count); i++ {
		row := data[i*layout.rowSize : (i+1)*layout.rowSize]
		pid := binary.LittleEndian.Uint32(row[layout.rowSize-4:])
		if _, ok := owners[pid]; !ok {
			continue
		}
		var address netip.Addr
		if layout.family == windows.AF_INET {
			address = netip.AddrFrom4([4]byte(row[layout.addressOffset:]))
		} else {
			address = netip.AddrFrom16([16]byte(row[layout.addressOffset:]))
			if scope := binary.LittleEndian.Uint32(row[layout.addressOffset+16:]); scope != 0 {
				address = address.WithZone(strconv.FormatUint(uint64(scope), 10))
			}
		}
		// The port occupies the first two bytes of its DWORD in network order.
		port := int(binary.BigEndian.Uint16(row[layout.portOffset:]))
		dst = append(dst, Listener{Protocol: layout.protocol, Address: address.String(), Port: port, PID: pid})
	}
	return dst, nil
}
