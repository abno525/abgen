// Package names looks up host names at the servers that know them. The PC's
// resolver would remember for up to half an hour that a name isn't there, and
// hide a new site for that long from the browser too.
package names

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"time"
)

const patience = 3 * time.Second // with the zone's own servers

type resolver struct {
	servers func(ctx context.Context, zone string) ([]string, error)
	port    string
	normal  func(ctx context.Context, host string) ([]string, error)
}

// Lookup returns where host leads to, like net.Resolver.LookupHost. For a name
// that only leads to another one, that may be the other one's name.
func Lookup(ctx context.Context, host string) ([]string, error) {
	r := resolver{port: "53", normal: net.DefaultResolver.LookupHost, servers: func(ctx context.Context, zone string) ([]string, error) {
		found, err := net.DefaultResolver.LookupNS(ctx, zone)
		var out []string
		for _, ns := range found {
			out = append(out, ns.Host)
		}
		return out, err
	}}
	return r.lookup(ctx, host)
}

// zones are the domains that host can be part of, the closest first. The name
// itself is only among them if nothing is above it but the top level.
func zones(host string) []string {
	labels := strings.Split(host, ".")
	if len(labels) == 2 {
		return []string{host}
	}
	var out []string
	for i := 1; i < len(labels)-1; i++ {
		out = append(out, strings.Join(labels[i:], "."))
	}
	return out
}

func (r resolver) lookup(ctx context.Context, host string) ([]string, error) {
	host = strings.TrimSuffix(host, ".")
	for _, zone := range zones(host) {
		all, err := r.servers(ctx, zone)
		if err != nil || len(all) == 0 {
			continue
		}
		if found, err, known := r.ask(ctx, all, host); known {
			return found, err
		}
		break
	}
	return r.normal(ctx, host)
}

// ask returns what the zone's servers say. Known is false if none of them answers.
func (r resolver) ask(ctx context.Context, servers []string, host string) (found []string, err error, known bool) {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	var next atomic.Uint32 // it asks for both kinds of addresses at once
	direct := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		at := servers[int(next.Add(1)-1)%len(servers)]
		return d.DialContext(ctx, network, net.JoinHostPort(at, r.port))
	}}
	var no *net.DNSError
	other, err := direct.LookupCNAME(ctx, host+".")
	if errors.As(err, &no) && no.IsNotFound {
		return nil, err, true
	} else if err != nil {
		return nil, err, false
	}
	if found, err = direct.LookupHost(ctx, host+"."); err != nil {
		found = []string{other} // which the PC's resolver may follow
	}
	return found, nil, true
}
