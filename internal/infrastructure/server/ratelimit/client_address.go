package ratelimit

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/pannpers/go-logging/logging"
)

// ClientAddressHeader is the request header the load balancer writes the
// address a request came from into, replacing a value the caller sent. A
// filter of every HTTPRoute in front of an API sets it (cloud-provisioning).
const ClientAddressHeader = "X-Client-Address"

// loadBalancerVia is what the load balancer adds to the Via header of every
// request it passes on.
const loadBalancerVia = "1.1 google"

var errNoClientAddress = errors.New(ClientAddressHeader + " holds no IP address")

// ClientAddress returns the address that identifies the caller of the RPC
// served with ctx: the value of [ClientAddressHeader] when it is an IP
// address, otherwise the address of the connection. Every limit counted per
// client uses it. X-Forwarded-For is not read: its last entry is the load
// balancer's own address and its first entries the caller can write.
//
// A request that came through the load balancer without an IP address in the
// header is logged as an error: its callers share the limits of the load
// balancer's connections until the route that served it sets the header.
func ClientAddress(ctx context.Context, logger *logging.Logger) string {
	info, ok := connect.CallInfoForServerContext(ctx)
	if !ok {
		return ""
	}
	value := info.RequestHeader().Get(ClientAddressHeader)
	if addr, err := netip.ParseAddr(value); err == nil {
		return addr.String()
	}
	if strings.Contains(strings.Join(info.RequestHeader().Values("Via"), ","), loadBalancerVia) {
		logger.Error(ctx, "request through the load balancer holds no client address", errNoClientAddress,
			slog.String("x_client_address", value),
		)
	}
	host, _, err := net.SplitHostPort(info.PeerAddr)
	if err != nil {
		return info.PeerAddr
	}
	return host
}
