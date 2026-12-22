package main

import (
	"math"
	"testing"
	"time"
)

// The parts of a split add up to the total and never go down as it grows:
// they are counters, and one that went down would be a counter's reset. Each
// stays within two of its share.
func TestSplitPartsAddUpAndNeverGoDown(t *testing.T) {
	carrierNames, carrierShares := []string{}, map[string]float64{}
	for _, c := range carriers {
		carrierNames, carrierShares[c.name] = append(carrierNames, c.name), c.share
	}
	countryNames, countryShares := []string{}, map[string]float64{}
	for _, c := range regions[0].countries {
		countryNames, countryShares[c.code] = append(countryNames, c.code), c.share
	}
	providerNames, providerShares := []string{}, map[string]float64{}
	for _, p := range providers {
		providerNames, providerShares[p.id] = append(providerNames, p.id), p.share
	}
	for _, s := range []struct {
		names  []string
		shares map[string]float64
	}{{carrierNames, carrierShares}, {countryNames, countryShares}, {providerNames, providerShares}, {regions[0].warehouses, warehouseShares}} {
		before := map[string]int{}
		for total := range 20000 {
			parts, sum := split(total, s.names, func(n string) float64 { return s.shares[n] }), 0
			for _, name := range s.names {
				sum += parts[name]
				if parts[name] < before[name] {
					t.Fatalf("%s goes from %d down to %d at %d", name, before[name], parts[name], total)
				}
				if off := float64(parts[name]) - float64(total)*s.shares[name]; off < -2 || off > 2 {
					t.Fatalf("%s has %d of %d, not its share %g", name, parts[name], total, s.shares[name])
				}
			}
			if sum != total {
				t.Fatalf("%v add up to %d, not %d", parts, sum, total)
			}
			before = parts
		}
	}
}

// The storefront's latency stays below its load balancer's, which includes it.
func TestTheShopIsFasterThanItsLoadBalancer(t *testing.T) {
	for i := range regions {
		for _, quantile := range []float64{0.5, 0.95} {
			shop, err := time.ParseDuration(shopLatency(i, quantile))
			balancer := -latencyMean(i, worldSeconds()) * math.Log(1-quantile)
			if ms := float64(shop.Milliseconds()); err != nil || ms <= 0 || ms >= balancer {
				t.Errorf("region %d, quantile %g: the shop says %v, its load balancer %g ms (%v)", i, quantile, shop, balancer, err)
			}
		}
	}
}
