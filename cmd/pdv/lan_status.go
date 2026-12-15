package main

import (
	"encoding/json"
	"net"
	"net/http"
	"sort"
	"strings"
)

type lanAddress struct {
	Interface string `json:"interface"`
	IP        string `json:"ip"`
	URL       string `json:"url"`
}

func networkInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Método não permitido", http.StatusMethodNotAllowed)
		return
	}

	const port = "2222"
	addresses := make([]lanAddress, 0)
	interfaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range interfaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, addr := range addrs {
				var ip net.IP
				switch value := addr.(type) {
				case *net.IPNet:
					ip = value.IP
				case *net.IPAddr:
					ip = value.IP
				}
				ip = ip.To4()
				if !isPrivateLANIPv4(ip) {
					continue
				}
				addresses = append(addresses, lanAddress{
					Interface: iface.Name,
					IP:        ip.String(),
					URL:       "http://" + ip.String() + ":" + port,
				})
			}
		}
	}

	sort.Slice(addresses, func(i, j int) bool {
		if addresses[i].Interface == addresses[j].Interface {
			return addresses[i].IP < addresses[j].IP
		}
		return addresses[i].Interface < addresses[j].Interface
	})

	hostname, _ := net.Hostname()
	jsonOut(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"hostname":    hostname,
		"mdns_url":    "http://markyspdv.local:" + port,
		"addresses":   addresses,
		"port":        port,
	})
}

func isPrivateLANIPv4(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
		return false
	}
	private := ip.IsPrivate()
	return private && !strings.HasPrefix(ip.String(), "169.254.")
}
