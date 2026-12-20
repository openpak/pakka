// SPDX-License-Identifier: AGPL-3.0-only
package agy

import (
	"bytes"
	"errors"
	"fmt"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"strings"
)

const (
	// MaxImagesPerCall bounds how many images are staged for one agy turn.
	MaxImagesPerCall = 4
	// MaxImageBytes bounds the size of a single image attachment (10 MiB).
	MaxImageBytes = 10 << 20
	// MaxTotalImageBytes bounds total staged image bytes per agy turn (20 MiB).
	MaxTotalImageBytes = 20 << 20
	// maxGIFPixels caps decoded GIF pixel count to guard against decompression bombs.
	maxGIFPixels = 25_000_000
)

// Image is a validated raster image attached to a chat message. Images are
// written read-only into a per-invocation temporary directory and removed as
// soon as the agy subprocess exits.
type Image struct {
	Name     string `json:"name,omitempty"`
	MIMEType string `json:"mime_type,omitempty"`
	Data     []byte `json:"-"`
}

type stagedImage struct {
	Path         string
	RelName      string
	OriginalName string
	MIMEType     string
	Size         int
}

// PrepareImage validates raw image bytes by magic header (never trusting the
// filename or Content-Type header), normalizes animated/static GIFs to their
// first PNG frame so agy's read_file tool can inspect them, and returns a
// bounded Image ready for staging.
func PrepareImage(name, _ string, data []byte) (Image, error) {
	if len(data) == 0 {
		return Image{}, errors.New("agy: empty image")
	}
	if len(data) > MaxImageBytes {
		return Image{}, fmt.Errorf("agy: image exceeds %d byte limit", MaxImageBytes)
	}
	mimeType, ext, ok := sniffImageFormat(data)
	if !ok {
		return Image{}, errors.New("agy: unsupported image format")
	}
	outData := data
	if ext == ".gif" {
		converted, err := gifFirstFrameToPNG(data)
		if err != nil {
			return Image{}, fmt.Errorf("agy: decode gif: %w", err)
		}
		if len(converted) > MaxImageBytes {
			return Image{}, fmt.Errorf("agy: converted image exceeds %d byte limit", MaxImageBytes)
		}
		outData = converted
		mimeType = "image/png"
	}
	return Image{
		Name:     sanitizeImageDisplayName(name),
		MIMEType: mimeType,
		Data:     outData,
	}, nil
}

func gifFirstFrameToPNG(data []byte) ([]byte, error) {
	cfg, err := gif.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxGIFPixels {
		return nil, errors.New("gif dimensions out of bounds")
	}
	img, err := gif.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func sniffImageFormat(data []byte) (mimeType, ext string, ok bool) {
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return "image/png", ".png", true
	}
	if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff {
		return "image/jpeg", ".jpg", true
	}
	if len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		return "image/webp", ".webp", true
	}
	if len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))) {
		return "image/gif", ".gif", true
	}
	if len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")) {
		brand := string(data[8:12])
		switch brand {
		case "heic", "heix", "hevc", "hevx", "heis", "hevm", "mif1", "msf1":
			return "image/heic", ".heic", true
		}
	}
	return "", "", false
}

func extensionForMIMEType(mimeType string) string {
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/heic", "image/heif":
		return ".heic"
	default:
		return ""
	}
}

func sanitizeImageDisplayName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	var sb strings.Builder
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == '"' || r == '`' || r == '\n' || r == '\r' {
			continue
		}
		sb.WriteRune(r)
		if sb.Len() >= 80 {
			break
		}
	}
	clean := strings.TrimSpace(sb.String())
	if clean == "." || clean == ".." {
		return ""
	}
	return clean
}

// collectMessageImages validates and bounds all images carried by messages.
func collectMessageImages(messages []Message) []Image {
	var out []Image
	total := 0
	for _, m := range messages {
		for _, img := range m.Images {
			if len(out) >= MaxImagesPerCall {
				return out
			}
			prep, err := PrepareImage(img.Name, img.MIMEType, img.Data)
			if err != nil {
				continue
			}
			if total+len(prep.Data) > MaxTotalImageBytes {
				continue
			}
			total += len(prep.Data)
			out = append(out, prep)
		}
	}
	return out
}

// stageImages writes validated images into a dedicated read-only temporary
// directory separate from the agy session home. Call cleanup unconditionally.
func stageImages(images []Image) (dir string, staged []stagedImage, cleanup func() error, err error) {
	if len(images) == 0 {
		return "", nil, func() error { return nil }, nil
	}
	dir, err = os.MkdirTemp("", "pakka-agy-img-")
	if err != nil {
		return "", nil, nil, fmt.Errorf("agy: create image dir: %w", err)
	}
	cleanup = func() error {
		_ = os.Chmod(dir, 0700)
		return os.RemoveAll(dir)
	}
	for i, img := range images {
		ext := extensionForMIMEType(img.MIMEType)
		if ext == "" {
			continue
		}
		rel := fmt.Sprintf("image-%d%s", i+1, ext)
		full := filepath.Join(dir, rel)
		if err := os.WriteFile(full, img.Data, 0400); err != nil {
			_ = cleanup()
			return "", nil, nil, fmt.Errorf("agy: write staged image: %w", err)
		}
		staged = append(staged, stagedImage{
			Path:         full,
			RelName:      rel,
			OriginalName: img.Name,
			MIMEType:     img.MIMEType,
			Size:         len(img.Data),
		})
	}
	if len(staged) == 0 {
		_ = cleanup()
		return "", nil, func() error { return nil }, nil
	}
	if err := os.Chmod(dir, 0500); err != nil {
		_ = cleanup()
		return "", nil, nil, fmt.Errorf("agy: lock image dir: %w", err)
	}
	return dir, staged, cleanup, nil
}
