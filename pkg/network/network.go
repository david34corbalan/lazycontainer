package network

import (
	"encoding/json"
	"fmt"
	"os/exec"
)

// Network is one network of the Apple container CLI. Whether a container uses
// it is not part of the network's JSON; it comes from the containers' network
// references (see container.Container.Networks). This package is read-only on
// purpose: it never creates, deletes or prunes networks.
type Network struct {
	Name        string
	Mode        string
	Plugin      string
	Created     string // RFC 3339
	IPv4Subnet  string
	IPv4Gateway string
	IPv6Subnet  string
	Labels      map[string]string
	Options     map[string]string // values of any JSON type, rendered as text
}

// listEntry is one element of `container network list --format json`.
type listEntry struct {
	ID            string `json:"id"`
	Configuration struct {
		Name         string            `json:"name"`
		Mode         string            `json:"mode"`
		Plugin       string            `json:"plugin"`
		CreationDate string            `json:"creationDate"`
		Labels       map[string]string `json:"labels"`
		Options      map[string]any    `json:"options"`
	} `json:"configuration"`
	Status struct {
		IPv4Gateway string `json:"ipv4Gateway"`
		IPv4Subnet  string `json:"ipv4Subnet"`
		IPv6Subnet  string `json:"ipv6Subnet"`
	} `json:"status"`
}

// ParseList parses the output of `container network list --format json`,
// keeping the CLI's order.
func ParseList(data []byte) ([]Network, error) {
	var entries []listEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("failed to parse network list JSON: %w", err)
	}
	nets := make([]Network, 0, len(entries))
	for _, e := range entries {
		c := e.Configuration
		name := c.Name
		if name == "" {
			name = e.ID
		}
		var opts map[string]string
		if len(c.Options) > 0 {
			opts = make(map[string]string, len(c.Options))
			for k, v := range c.Options {
				opts[k] = fmt.Sprint(v)
			}
		}
		nets = append(nets, Network{
			Name:        name,
			Mode:        c.Mode,
			Plugin:      c.Plugin,
			Created:     c.CreationDate,
			IPv4Subnet:  e.Status.IPv4Subnet,
			IPv4Gateway: e.Status.IPv4Gateway,
			IPv6Subnet:  e.Status.IPv6Subnet,
			Labels:      c.Labels,
			Options:     opts,
		})
	}
	return nets, nil
}

// ListAll runs `container network list --format json`.
func ListAll() ([]Network, error) {
	output, err := exec.Command("container", "network", "list", "--format", "json").Output()
	if err != nil {
		return nil, err
	}
	return ParseList(output)
}
