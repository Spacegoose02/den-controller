package plugin

import (
	"cmp"
	"slices"
	"strconv"
)

// Link is one connection of a network device.
type Link struct {
	Name   string  `json:"name"`
	Kind   string  `json:"kind"` // wan, device, network, port or wifi
	Node   string  `json:"node,omitempty"`
	State  string  `json:"state"` // up, warn, bad, down (nothing connected) or off
	Detail string  `json:"detail,omitempty"`
	In     float64 `json:"in"`  // bytes received so far, -1 unknown
	Out    float64 `json:"out"` // bytes sent so far, -1 unknown
}

var linkOrder = []string{"wan", "device", "network", "port", "wifi"}

func sortLinks(l []Link) {
	slices.SortStableFunc(l, func(a, b Link) int {
		return cmp.Or(slices.Index(linkOrder, a.Kind)-slices.Index(linkOrder, b.Kind), natural(a.Node, b.Node), natural(a.Name, b.Name))
	})
}

// natural compares names so that lan2 comes before lan10.
func natural(a, b string) int {
	for a != "" && b != "" {
		x, y := digits(a), digits(b)
		if x > 0 && y > 0 {
			p, _ := strconv.Atoi(a[:x])
			q, _ := strconv.Atoi(b[:y])
			if p != q {
				return cmp.Compare(p, q)
			}
			a, b = a[x:], b[y:]
			continue
		}
		if a[0] != b[0] {
			return cmp.Compare(a[0], b[0])
		}
		a, b = a[1:], b[1:]
	}
	return cmp.Compare(len(a), len(b))
}

func digits(s string) int {
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}
