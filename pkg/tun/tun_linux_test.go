//go:build linux

package tun

import (
	"net"
	"reflect"
	"testing"
)

func TestIPRouteArgsUsesReplace(t *testing.T) {
	tests := []struct {
		name string
		dst  string
		want []string
	}{
		{
			name: "ipv4",
			dst:  "192.0.2.0/24",
			want: []string{"ip", "route", "replace", "192.0.2.0/24", "dev", "utun0"},
		},
		{
			name: "ipv6",
			dst:  "2001:db8::/32",
			want: []string{"ip", "-6", "route", "replace", "2001:db8::/32", "dev", "utun0"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, dst, err := net.ParseCIDR(tt.dst)
			if err != nil {
				t.Fatal(err)
			}
			got := ipRouteArgs(Route{Dst: *dst}, "utun0")
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ipRouteArgs() = %v, want %v", got, tt.want)
			}
		})
	}
}
