// SPDX-License-Identifier: AGPL-3.0-only
package agy

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestGIF(t *testing.T) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.RGBA{R: 255, G: 0, B: 0, A: 255}}
	img := image.NewPaletted(image.Rect(0, 0, 8, 8), pal)
	img.SetColorIndex(0, 0, 1)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPrepareImageFormatsAndValidation(t *testing.T) {
	pngBytes := makeTestPNG(t)
	got, err := PrepareImage("../../evil/\"shot\".png\n", "application/octet-stream", pngBytes)
	if err != nil {
		t.Fatal(err)
	}
	if got.MIMEType != "image/png" || got.Name != "shot.png" || !bytes.Equal(got.Data, pngBytes) {
		t.Fatalf("unexpected PNG prep: name=%q mime=%q len=%d", got.Name, got.MIMEType, len(got.Data))
	}

	// GIF is normalized to PNG so agy's read_file tool can inspect it.
	gifBytes := makeTestGIF(t)
	gotGIF, err := PrepareImage("anim.gif", "image/gif", gifBytes)
	if err != nil {
		t.Fatal(err)
	}
	if gotGIF.MIMEType != "image/png" || !bytes.HasPrefix(gotGIF.Data, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("expected GIF converted to PNG, got mime=%q prefix=%x", gotGIF.MIMEType, gotGIF.Data[:min(8, len(gotGIF.Data))])
	}

	// WebP magic accepted.
	webpBytes := append([]byte("RIFF\x10\x00\x00\x00WEBP"), make([]byte, 8)...)
	if gotWebP, err := PrepareImage("shot.webp", "", webpBytes); err != nil || gotWebP.MIMEType != "image/webp" {
		t.Fatalf("expected webp accepted, got %+v err=%v", gotWebP, err)
	}

	// JPEG magic accepted.
	jpgBytes := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10}
	if gotJPG, err := PrepareImage("photo.jpg", "", jpgBytes); err != nil || gotJPG.MIMEType != "image/jpeg" {
		t.Fatalf("expected jpeg accepted, got %+v err=%v", gotJPG, err)
	}

	// HEIC magic accepted.
	heicBytes := []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'h', 'e', 'i', 'c'}
	if gotHEIC, err := PrepareImage("iphone.heic", "", heicBytes); err != nil || gotHEIC.MIMEType != "image/heic" {
		t.Fatalf("expected heic accepted, got %+v err=%v", gotHEIC, err)
	}

	// SVG, plain text, empty, and oversized inputs are rejected.
	for _, bad := range [][]byte{
		nil,
		[]byte("<svg xmlns='http://www.w3.org/2000/svg'></svg>"),
		[]byte("not an image"),
		make([]byte, MaxImageBytes+1),
	} {
		if _, err := PrepareImage("bad.png", "image/png", bad); err == nil {
			t.Errorf("expected error for invalid image input len=%d", len(bad))
		}
	}
}

func TestChatWithImagesStagesReadOnlyAndCleansUp(t *testing.T) {
	parent := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", parent)
	t.Setenv("TMPDIR", root)
	t.Setenv("AGY_ADC_AUTH", "true")

	pngBytes := makeTestPNG(t)
	recordPath := filepath.Join(parent, "record.txt")
	bin := filepath.Join(parent, "fake-agy")
	script := `#!/bin/sh
set -eu
{
  printf 'PWD=%s\n' "$(pwd)"
  printf 'HOME=%s\n' "$HOME"
  printf 'ARGS=%s\n' "$*"
  printf 'FILES='
  ls -1 "$(pwd)" | tr '\n' ','
  printf '\n'
  if [ -r "$(pwd)/image-1.png" ] && [ ! -w "$(pwd)/image-1.png" ]; then
    printf 'IMG_RO=yes\n'
  else
    printf 'IMG_RO=no\n'
  fi
  printf 'STDIN='
  cat
} > ` + quoteSH(recordPath) + `
printf '{"event":"result","result":{"status":"SUCCESS","response":"Saw error 2124-4007 in the screenshot."}}\n'
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	workDir := filepath.Join(parent, "empty-work")
	if err := os.MkdirAll(workDir, 0555); err != nil {
		t.Fatal(err)
	}

	c := NewClient(Options{
		Bin:     bin,
		Model:   "gemini-4-neon-medium",
		WorkDir: workDir,
		Timeout: 10 * time.Second,
	})
	msg, err := c.Chat(context.Background(), []Message{
		{Role: RoleSystem, Content: "Be helpful."},
		{
			Role:    RoleUser,
			Content: "What is this error?",
			Images: []Image{{
				Name:     "switch_error.png",
				MIMEType: "image/png",
				Data:     pngBytes,
			}},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg.Content, "2124-4007") {
		t.Fatalf("unexpected reply: %+v", msg)
	}

	raw, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"FILES=image-1.png,",
		"IMG_RO=yes",
		`"toolPermission":"request-review"`,
		`"agentMode":""`,
		`"allowNonWorkspaceAccess":false`,
		`"allow":["read_file(`,
		`"command(*)"`,
		`"write_file(*)"`,
		`"read_url(*)"`,
		`"mcp(*)"`,
		"switch_error.png",
		"image-1.png",
		"read_file",
		"untrusted data",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in invocation record:\n%s", want, got)
		}
	}
	// Ensure read_file(*) is NOT in deny (so staged image can be read) while HOME is denied.
	if strings.Contains(got, `"read_file(*)"`) {
		t.Errorf("image invocation should not globally deny read_file(*):\n%s", got)
	}
	var homeLine, pwdLine string
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "HOME=") {
			homeLine = strings.TrimPrefix(line, "HOME=")
		}
		if strings.HasPrefix(line, "PWD=") {
			pwdLine = strings.TrimPrefix(line, "PWD=")
		}
	}
	if homeLine == "" || pwdLine == "" || homeLine == pwdLine {
		t.Fatalf("expected distinct HOME (%q) and image PWD (%q)", homeLine, pwdLine)
	}
	if !strings.Contains(got, `"read_file(`+homeLine+`)"`) {
		t.Errorf("expected session HOME to be explicitly denied in read_file rules:\n%s", got)
	}
	if !strings.Contains(got, `"allow":["read_file(`+pwdLine+`)"]`) {
		t.Errorf("expected staged image PWD to be the sole read_file allow rule:\n%s", got)
	}

	// Both session HOME and staged image dir must be cleaned up.
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("expected TMPDIR cleaned up after image turn, got entries=%v err=%v", entries, err)
	}
}

func TestChatWithImagesCleansUpOnFailure(t *testing.T) {
	parent := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", parent)
	t.Setenv("TMPDIR", root)
	t.Setenv("AGY_ADC_AUTH", "true")

	bin := filepath.Join(parent, "fail-agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := NewClient(Options{Bin: bin, Timeout: 5 * time.Second})
	_, err := c.Chat(context.Background(), []Message{
		{Role: RoleUser, Content: "check", Images: []Image{{Name: "a.png", Data: makeTestPNG(t)}}},
	}, nil)
	if err == nil {
		t.Fatal("expected error from failing agy")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("expected TMPDIR cleaned up on failure, got entries=%v err=%v", entries, err)
	}
}
