// Package undo holds the helper that takes back a change to an OPNsense
// firewall, unless somebody confirms in time that everything still works.
package undo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"fmt"
	"strings"
)

//go:embed helper
var helper embed.FS

// Commands puts the helper on a firewall when root pastes it into a terminal.
// It carries the files itself, so the firewall downloads nothing, and works in
// both sh and csh, which is root's shell there.
func Commands() string {
	var b strings.Builder
	packed := archive()
	text := base64.StdEncoding.EncodeToString(packed)
	// Few long lines, because csh can lose what waits in the terminal after each
	// one: of pastes with 64 characters a line, one in ten didn't arrive whole.
	// None of a thousand with 900 did that ("lab.py paste").
	b.WriteString("fold -w 64 << END | openssl base64 -d > /root/den-undo.tgz\n")
	for len(text) > 0 {
		n := min(900, len(text))
		b.WriteString(text[:n] + "\n")
		text = text[n:]
	}
	// A terminal can drop part of a long paste, so check that all of it came.
	fmt.Fprintf(&b, `END
openssl dgst -sha256 /root/den-undo.tgz | grep -q %x || echo "Part of the text got lost." > /root/den-undo.tgz
mkdir -p /root/den-undo && tar -xzf /root/den-undo.tgz -C /root/den-undo && sh /root/den-undo/install.sh || echo "The helper was NOT installed. Paste the commands again."
rm -rf /root/den-undo /root/den-undo.tgz
`, sha256.Sum256(packed))
	return b.String()
}

// archive is the same on every start, so the commands are too.
func archive() []byte {
	files, err := helper.ReadDir("helper")
	if err != nil {
		panic(err) // it's part of the program
	}
	var out bytes.Buffer
	z, _ := gzip.NewWriterLevel(&out, gzip.BestCompression)
	t := tar.NewWriter(z)
	for _, f := range files {
		b, err := helper.ReadFile("helper/" + f.Name())
		if err == nil {
			err = t.WriteHeader(&tar.Header{Name: f.Name(), Mode: 0o644, Size: int64(len(b)), Format: tar.FormatUSTAR})
		}
		if err == nil {
			_, err = t.Write(b)
		}
		if err != nil {
			panic(err)
		}
	}
	if t.Close() != nil || z.Close() != nil {
		panic("the undo helper can't be packed")
	}
	return out.Bytes()
}
