package main

import (
	"net"
	"net/http"

	"github.com/skip2/go-qrcode"
	"os"
	"sort"
	"strings"
)

type lanAddress struct {
	Interface string `json:"interface"`
	IP        string `json:"ip"`
	URL       string `json:"url"`
	MobileURL string `json:"mobile_url"`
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
					MobileURL: "http://" + ip.String() + ":" + port + "/mobile",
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

	hostname, _ := os.Hostname()
	jsonOut(w, http.StatusOK, map[string]any{
		"status":          "ok",
		"hostname":        hostname,
		"mdns_url":        "http://markyspdv.local:" + port,
		"mdns_mobile_url": "http://markyspdv.local:" + port + "/mobile",
		"addresses":       addresses,
		"port":            port,
	})
}

func isPrivateLANIPv4(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
		return false
	}
	private := ip.IsPrivate()
	return private && !strings.HasPrefix(ip.String(), "169.254.")
}

func networkQR(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Método não permitido", http.StatusMethodNotAllowed)
		return
	}
	const port = "2222"
	ipValue := strings.TrimSpace(r.URL.Query().Get("ip"))
	var target string
	if ipValue == "mdns" {
		target = "http://markyspdv.local:" + port
	} else {
		ip := net.ParseIP(ipValue).To4()
		if !isPrivateLANIPv4(ip) {
			http.Error(w, "Endereço de rede inválido", http.StatusBadRequest)
			return
		}
		target = "http://" + ip.String() + ":" + port
	}
	if r.URL.Query().Get("path") == "/mobile" {
		target += "/mobile"
	}
	png, err := qrcode.Encode(target, qrcode.Medium, 280)
	if err != nil {
		http.Error(w, "Não foi possível gerar o QR Code", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(png)
}
