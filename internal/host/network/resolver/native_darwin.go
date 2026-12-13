package resolver

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/miekg/dns"
	"golang.org/x/sys/unix"
)

func discover(ctx context.Context) (routes, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	data, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--dns").Output()
	if err != nil {
		return routes{}, fmt.Errorf("read macOS DNS configuration: %w", err)
	}

	table, err := parseDNS(string(data))
	if err != nil {
		return table, err
	}

	// A VPN can install two /1 routes without replacing the /0 route.
	data, err = exec.CommandContext(ctx, "/sbin/route", "-n", "get", "1.1.1.2").Output()
	if err != nil {
		return table, fmt.Errorf("read macOS default interface: %w", err)
	}

	table.iface, err = routeInterface(string(data))

	return table, err
}

// DNSServiceQueryRecord returns wire-format RDATA and the remaining TTL,
// including for multicast routes with no nameserver in scutil.
var (
	queryRecord    func(*uintptr, uint32, uint32, string, uint16, uint16, uintptr, *nativeResult) int32
	socketFD       func(uintptr) int32
	processResult  func(uintptr) int32
	deallocate     func(uintptr)
	recordCallback = purego.NewCallback(receiveRecord)
)

func init() {
	purego.RegisterLibFunc(&queryRecord, purego.RTLD_DEFAULT, "DNSServiceQueryRecord")
	purego.RegisterLibFunc(&socketFD, purego.RTLD_DEFAULT, "DNSServiceRefSockFD")
	purego.RegisterLibFunc(&processResult, purego.RTLD_DEFAULT, "DNSServiceProcessResult")
	purego.RegisterLibFunc(&deallocate, purego.RTLD_DEFAULT, "DNSServiceRefDeallocate")
}

type nativeResult struct {
	reply *dns.Msg
	err   error
	done  bool
}

func receiveRecord(_ uintptr, flags, _ uint32, code int32, name *byte, kind, class, size uint16, data *byte, ttl uint32, result *nativeResult) {
	const (
		more     = 1
		add      = 2
		noName   = -65538
		noRecord = -65554
	)

	if result.err != nil {
		return
	}

	result.done = flags&more == 0

	switch code {
	case noName:
		result.reply.Rcode = dns.RcodeNameError
		return
	case noRecord:
		return
	case 0:
	default:
		result.err = fmt.Errorf("DNSServiceQueryRecord callback: %d", code)
		return
	}

	if flags&add == 0 || data == nil || size == 0 {
		result.err = errors.New("missing or withdrawn DNS record")
		return
	}

	header := dns.RR_Header{Name: unix.BytePtrToString(name), Rrtype: kind, Class: class, Rdlength: size, Ttl: ttl}

	rr, _, err := dns.UnpackRRWithHeader(header, unsafe.Slice(data, size), 0)
	if err != nil {
		result.err = fmt.Errorf("decode native DNS record: %w", err)
		return
	}

	result.reply.Answer = append(result.reply.Answer, dns.Copy(rr))
	result.done = result.done && kind != dns.TypeCNAME
}

func nativeQuery(ctx context.Context, query *dns.Msg) ([]byte, error) {
	q := query.Question[0]
	if q.Qtype != dns.TypeA && q.Qtype != dns.TypeAAAA {
		return nil, errors.New("system address lookup requires A or AAAA")
	}

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	result := new(nativeResult)
	result.reply = new(dns.Msg).SetReply(query)

	var pin runtime.Pinner

	pin.Pin(result)
	defer pin.Unpin()

	const returnIntermediates = 0x1000

	var ref uintptr
	if code := queryRecord(&ref, returnIntermediates, 0, q.Name, q.Qtype, q.Qclass, recordCallback, result); code != 0 {
		return nil, fmt.Errorf("DNSServiceQueryRecord: %d", code)
	}
	defer deallocate(ref)

	var fd unix.PollFd

	fd.Fd, fd.Events = socketFD(ref), unix.POLLIN

	for !result.done && result.err == nil {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("wait for system DNS: %w", err)
		}

		n, err := unix.Poll([]unix.PollFd{fd}, 50)
		if errors.Is(err, unix.EINTR) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("poll system DNS: %w", err)
		}

		if n == 0 {
			continue
		}

		if code := processResult(ref); code != 0 {
			return nil, fmt.Errorf("DNSServiceProcessResult: %d", code)
		}
	}

	if result.err != nil {
		return nil, result.err
	}

	return pack(result.reply)
}
