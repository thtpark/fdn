//go:build darwin

package display

import (
	"context"
	"encoding/binary"
	"net"

	"golang.org/x/sys/unix"
)

// darwinKernelTCPListening inspects XNU's net.inet.tcp.pcblist_n table directly
// so a non-root computer-owning user passively sees UID-0 launchd/screensharingd
// listeners (such as port 5900) without opening a TCP connection.
func darwinKernelTCPListening(ctx context.Context, host, port string) (bool, error) {
	if err := contextError(ctx); err != nil {
		return false, err
	}
	b, err := unix.SysctlRaw("net.inet.tcp.pcblist_n")
	if err != nil || len(b) < 24 {
		return false, contextError(ctx)
	}
	hdrLen := int(binary.LittleEndian.Uint32(b[:4]))
	if hdrLen < 24 || hdrLen > len(b) {
		return false, nil
	}
	pos := hdrLen
	var curPort uint16
	var curHost string
	hasPCB := false
	for pos+4 <= len(b) {
		rlen := int(binary.LittleEndian.Uint32(b[pos : pos+4]))
		if rlen == 0 {
			pos += 4
			hasPCB = false
			continue
		}
		if pos+8 > len(b) || rlen < 8 || pos+rlen > len(b) {
			break
		}
		rkind := binary.LittleEndian.Uint32(b[pos+4 : pos+8])
		if rlen == 24 && rkind == 0 {
			break
		}
		rec := b[pos : pos+rlen]
		switch rkind {
		case 0x10: // XSO_INPCB (xinpcb_n)
			if len(rec) >= 80 {
				curPort = binary.BigEndian.Uint16(rec[18:20])
				vflag := rec[44]
				switch {
				case vflag&0x1 != 0:
					ip := net.IP(rec[76:80])
					if ip.IsUnspecified() {
						curHost = "*"
					} else {
						curHost = ip.String()
					}
				case vflag&0x2 != 0:
					ip := net.IP(rec[64:80])
					if ip.IsUnspecified() {
						curHost = "*"
					} else {
						curHost = "[" + ip.String() + "]"
					}
				default:
					curHost = "*"
				}
				hasPCB = true
			}
		case 0x20: // XSO_TCPCB (xtcpcb_n)
			if hasPCB && len(rec) >= 40 {
				tState := int32(binary.LittleEndian.Uint32(rec[36:40]))
				if tState == 1 { // TCPS_LISTEN
					addr := net.JoinHostPort(stringsTrimBrackets(curHost), itoaUint16(curPort))
					if curHost == "*" {
						addr = "*:" + itoaUint16(curPort)
					}
					if backendListenerMatches(addr, host, port) {
						return true, nil
					}
				}
				hasPCB = false
			}
		}
		pos += rlen
	}
	return false, contextError(ctx)
}

func stringsTrimBrackets(h string) string {
	if len(h) >= 2 && h[0] == '[' && h[len(h)-1] == ']' {
		return h[1 : len(h)-1]
	}
	return h
}

func itoaUint16(v uint16) string {
	if v == 0 {
		return "0"
	}
	var buf [5]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
