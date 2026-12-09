package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
)

// num decodes a JSON number, numeric string or boolean; Proxmox is not consistent about which it sends.
type num float64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	switch s {
	case "", "null", "false":
		*n = 0
		return nil
	case "true":
		*n = 1
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		f = 0
	}
	*n = num(f)
	return nil
}

func decodeList(raw []byte) ([]json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("empty response")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, errors.New("unexpected response shape")
	}
	return items, nil
}

func pct(used, total num) float64 {
	if total <= 0 || used < 0 {
		return 0
	}
	return float64(used) / float64(total) * 100
}

// Guest is one qemu VM or lxc container.
type Guest struct {
	VMID, Name, Type, Node, Status string
	CPUPct, MemPct, Uptime         float64
}

// Node is one cluster node.
type Node struct {
	Name, Status           string
	Online                 bool
	CPUPct, MemPct, Uptime float64
}

// Storage is one storage as seen from one node; shared storages appear once.
type Storage struct {
	ID, Node, Type, Status string
	Shared, Active         bool
	Used, Total, UsedPct   float64
}

type pveResource struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	VMID       num    `json:"vmid"`
	Name       string `json:"name"`
	Node       string `json:"node"`
	Status     string `json:"status"`
	Storage    string `json:"storage"`
	PluginType string `json:"plugintype"`
	CPU        num    `json:"cpu"`
	Mem        num    `json:"mem"`
	MaxMem     num    `json:"maxmem"`
	Disk       num    `json:"disk"`
	MaxDisk    num    `json:"maxdisk"`
	Uptime     num    `json:"uptime"`
	Template   num    `json:"template"`
	Shared     num    `json:"shared"`
}

func parseGuests(raw []byte) ([]Guest, error) {
	items, err := decodeList(raw)
	if err != nil {
		return nil, err
	}
	var out []Guest
	for _, it := range items {
		var r pveResource
		if json.Unmarshal(it, &r) != nil || (r.Type != "qemu" && r.Type != "lxc") || r.VMID <= 0 || r.Template != 0 {
			continue
		}
		out = append(out, Guest{
			VMID: strconv.FormatInt(int64(r.VMID), 10), Name: r.Name, Type: r.Type, Node: r.Node, Status: r.Status,
			CPUPct: float64(r.CPU) * 100, MemPct: pct(r.Mem, r.MaxMem), Uptime: float64(r.Uptime),
		})
	}
	return out, nil
}

func parseNodes(raw []byte) ([]Node, error) {
	items, err := decodeList(raw)
	if err != nil {
		return nil, err
	}
	var out []Node
	for _, it := range items {
		var r pveResource
		var n struct {
			Node string `json:"node"`
		}
		if json.Unmarshal(it, &r) != nil || json.Unmarshal(it, &n) != nil || n.Node == "" {
			continue
		}
		out = append(out, Node{
			Name: n.Node, Status: r.Status, Online: r.Status == "online",
			CPUPct: float64(r.CPU) * 100, MemPct: pct(r.Mem, r.MaxMem), Uptime: float64(r.Uptime),
		})
	}
	return out, nil
}

func parseStorages(raw []byte) ([]Storage, error) {
	items, err := decodeList(raw)
	if err != nil {
		return nil, err
	}
	var out []Storage
	seenShared := map[string]bool{}
	for _, it := range items {
		var r pveResource
		if json.Unmarshal(it, &r) != nil || r.Type != "storage" || r.Storage == "" {
			continue
		}
		shared := r.Shared != 0
		if shared {
			if seenShared[r.Storage] {
				continue
			}
			seenShared[r.Storage] = true
		}
		active := r.Status == "available" && r.MaxDisk > 0
		s := Storage{ID: r.Storage, Node: r.Node, Type: r.PluginType, Status: r.Status, Shared: shared, Active: active,
			Used: float64(r.Disk), Total: float64(r.MaxDisk)}
		if active {
			s.UsedPct = pct(r.Disk, r.MaxDisk)
		}
		out = append(out, s)
	}
	return out, nil
}

// PVEData is one poll of the Proxmox VE API; each part carries its own error so one failing endpoint does not hide the rest.
type PVEData struct {
	Configured                      bool
	Guests                          []Guest
	Nodes                           []Node
	Storage                         []Storage
	GuestsErr, NodesErr, StorageErr error
}

func fetchPVE(ctx context.Context, c *apiClient) PVEData {
	d := PVEData{Configured: true}
	d.Guests, d.GuestsErr = fetchParsed(ctx, c, "/api2/json/cluster/resources", url.Values{"type": {"vm"}}, parseGuests)
	d.Nodes, d.NodesErr = fetchParsed(ctx, c, "/api2/json/nodes", nil, parseNodes)
	d.Storage, d.StorageErr = fetchParsed(ctx, c, "/api2/json/cluster/resources", url.Values{"type": {"storage"}}, parseStorages)
	return d
}

func fetchParsed[T any](ctx context.Context, c *apiClient, path string, q url.Values, parse func([]byte) ([]T, error)) ([]T, error) {
	raw, err := c.get(ctx, path, q)
	if err != nil {
		return nil, err
	}
	return parse(raw)
}
