package image

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// NoTag is the tag shown for an image that is referenced only by digest.
const NoTag = "<none>"

type Image struct {
	Name      string // reference without registry noise (docker.io/, library/) and tag
	Tag       string // NoTag for a dangling image
	Digest    string // first 12 hex chars of the image ID
	Reference string // full reference, as the CLI accepts it (inspect, delete)
	Dangling  bool   // referenced without a tag
}

type ImageDetails struct {
	Name    string
	Id      string
	Size    int64
	Created string
}

type imageInspectRaw struct {
	Name  string `json:"name"`
	Index struct {
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
	} `json:"index"`
	Variants []struct {
		Config struct {
			Created string `json:"created"`
		} `json:"config"`
	} `json:"variants"`
}

// listEntry is one element of `container image list --format json`.
type listEntry struct {
	ID            string `json:"id"`
	Configuration struct {
		Name       string `json:"name"`
		Descriptor struct {
			Digest string `json:"digest"`
		} `json:"descriptor"`
	} `json:"configuration"`
}

// splitReference derives the display name and the tag of a full reference.
// A reference with a digest and no tag (name@sha256:...) has no tag. The tag
// is the text after the last ':' that follows the last '/', so a registry
// port (localhost:5000/app) is not mistaken for a tag.
func splitReference(ref string) (name, tag string) {
	base := ref
	if i := strings.Index(base, "@"); i >= 0 {
		base = base[:i]
	}
	name = base
	if i := strings.LastIndex(base, ":"); i > strings.LastIndex(base, "/") {
		name, tag = base[:i], base[i+1:]
	}
	name = strings.TrimPrefix(name, "docker.io/")
	name = strings.TrimPrefix(name, "library/")
	return name, tag
}

// ParseList parses the output of `container image list --format json`,
// keeping the CLI's order.
func ParseList(data []byte) ([]Image, error) {
	var entries []listEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("failed to parse image list JSON: %w", err)
	}
	images := make([]Image, 0, len(entries))
	for _, e := range entries {
		ref := e.Configuration.Name
		name, tag := splitReference(ref)
		id := e.ID
		if id == "" {
			id = strings.TrimPrefix(e.Configuration.Descriptor.Digest, "sha256:")
		}
		img := Image{Name: name, Tag: tag, Digest: id[:min(12, len(id))], Reference: ref}
		if tag == "" {
			img.Tag, img.Dangling = NoTag, true
		}
		images = append(images, img)
	}
	return images, nil
}

func ListAll() ([]Image, error) {
	output, err := exec.Command("container", "image", "list", "--format", "json").Output()
	if err != nil {
		return nil, err
	}
	return ParseList(output)
}

// Delete removes one image by its full reference. It never prunes: the CLI's
// prune would also remove untagged images that a container still uses.
func Delete(reference string) error {
	if reference == "" || strings.HasPrefix(reference, "-") {
		return fmt.Errorf("invalid image reference %q", reference)
	}
	out, err := exec.Command("container", "image", "delete", reference).CombinedOutput()
	return deleteError(out, err)
}

// deleteError turns the CLI's output into the error shown to the user.
func deleteError(output []byte, err error) error {
	if err == nil {
		return nil
	}
	if msg := strings.TrimSpace(string(output)); msg != "" {
		return errors.New(msg)
	}
	return err
}

func GetDetails(name string) (ImageDetails, error) {
	rawJSON, err := inspect(name)
	if err != nil {
		return ImageDetails{}, err
	}

	var entries []imageInspectRaw
	if err := json.Unmarshal([]byte(rawJSON), &entries); err != nil {
		return ImageDetails{}, fmt.Errorf("failed to parse image JSON: %w", err)
	}
	if len(entries) == 0 {
		return ImageDetails{}, fmt.Errorf("no image entries found in inspect output")
	}

	e := entries[0]
	created := ""
	if len(e.Variants) > 0 {
		created = e.Variants[0].Config.Created
	}

	imageDetails := ImageDetails{
		Name:    e.Name,
		Id:      e.Index.Digest,
		Size:    e.Index.Size,
		Created: created,
	}
	return imageDetails, nil
}

func inspect(name string) (string, error) {
	output, err := exec.Command("container", "image", "inspect", name).Output()
	if err != nil {
		return "Error inspecting image", err
	}

	return string(output), nil
}
