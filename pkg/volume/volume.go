package volume

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Volume is one named volume of the Apple container CLI. Whether a container
// uses it is not part of the volume's JSON; it comes from the containers'
// mounts (see container.Container.Volumes).
type Volume struct {
	Name   string
	Driver string
	Format string
	Source string // path of the volume image on the host

	// CapacityBytes is the provisioned size of the (sparse) image, not the
	// space the volume really uses.
	CapacityBytes uint64
	Created       string // RFC 3339
	Labels        map[string]string
}

// listEntry is one element of `container volume list --format json`.
type listEntry struct {
	ID            string `json:"id"`
	Configuration struct {
		Name         string            `json:"name"`
		Driver       string            `json:"driver"`
		Format       string            `json:"format"`
		Source       string            `json:"source"`
		SizeInBytes  uint64            `json:"sizeInBytes"`
		CreationDate string            `json:"creationDate"`
		Labels       map[string]string `json:"labels"`
	} `json:"configuration"`
}

// ParseList parses the output of `container volume list --format json`,
// keeping the CLI's order.
func ParseList(data []byte) ([]Volume, error) {
	var entries []listEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("failed to parse volume list JSON: %w", err)
	}
	vols := make([]Volume, 0, len(entries))
	for _, e := range entries {
		c := e.Configuration
		name := c.Name
		if name == "" {
			name = e.ID
		}
		vols = append(vols, Volume{
			Name:          name,
			Driver:        c.Driver,
			Format:        c.Format,
			Source:        c.Source,
			CapacityBytes: c.SizeInBytes,
			Created:       c.CreationDate,
			Labels:        c.Labels,
		})
	}
	return vols, nil
}

func ListAll() ([]Volume, error) {
	output, err := exec.Command("container", "volume", "list", "--format", "json").Output()
	if err != nil {
		return nil, err
	}
	return ParseList(output)
}

// Delete removes the named volumes with `container volume delete <names...>`
// and nothing else: never prune and never --all, which can destroy data that
// the user did not choose. A name that is empty or starts with '-' (a flag)
// is rejected before the CLI runs.
//
// The CLI exits 0 even when it refuses (a volume used by a stopped container),
// so the output is read too; callers should still list the volumes afterwards.
func Delete(names ...string) error {
	if len(names) == 0 {
		return errors.New("no volume names given")
	}
	for _, n := range names {
		if n == "" || strings.HasPrefix(n, "-") {
			return fmt.Errorf("invalid volume name %q", n)
		}
	}
	args := append([]string{"volume", "delete"}, names...)
	out, err := exec.Command("container", args...).CombinedOutput()
	return checkDeleteOutput(string(out), err)
}

// checkDeleteOutput interprets what `volume delete` printed. A failure shows
// as the text "failed to delete volume" / "delete failed" even with exit code
// 0. The error message is the CLI's own: the line that names the failed
// volume, else the first non-empty line.
func checkDeleteOutput(out string, err error) error {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	for _, l := range lines {
		if strings.Contains(l, "failed to delete volume") {
			return errors.New(l)
		}
	}
	for _, l := range lines {
		if strings.Contains(l, "delete failed") {
			return errors.New(l)
		}
	}
	if err != nil {
		if len(lines) > 0 {
			return errors.New(lines[0])
		}
		return err
	}
	return nil
}
