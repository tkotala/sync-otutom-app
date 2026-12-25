package netpath

import (
	"context"
	"errors"
	"net/netip"
)

var (
	hopTarget = netip.AddrFrom4([4]byte{192, 0, 2, 1}) // TEST-NET, nikomu nepatří
	errNoHop  = errors.New("na paket nikdo neodpověděl")
)

// Hop pošle na rozhraní i jeden paket s daným TTL a vrátí adresu, která ho zahodila.
func Hop(ctx context.Context, p Platform, i Iface, ttl int) (netip.Addr, error) {
	if ttl < 1 || ttl > 255 {
		return netip.Addr{}, errors.New("neplatné TTL")
	}
	if err := ctx.Err(); err != nil {
		return netip.Addr{}, err
	}
	for _, a := range i.Addrs {
		if src := a.Addr().Unmap(); src.Is4() {
			hop, err := hopFrom(ctx, p, i, src, ttl)
			if err == nil && hop == src { // „nedostupné“ ohlásil vlastní systém, ne síť
				return netip.Addr{}, errNoHop
			}
			return hop, err
		}
	}
	return netip.Addr{}, errors.New("rozhraní nemá adresu IPv4")
}
