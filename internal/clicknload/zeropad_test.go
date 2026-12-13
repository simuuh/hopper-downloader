package clicknload

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"testing"
)

// encryptZeroPadded mimics what real Click'n'Load senders (filecrypt.cc,
// JDownloader's own reference implementation) produce: AES-128-CBC with
// key = IV and the plaintext padded with NUL bytes, not PKCS7.
func encryptZeroPadded(t *testing.T, plaintext, hexKey string) string {
	t.Helper()
	key, _ := hex.DecodeString(hexKey)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte(plaintext)
	if rem := len(data) % aes.BlockSize; rem != 0 {
		data = append(data, make([]byte, aes.BlockSize-rem)...)
	}
	out := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, key).CryptBlocks(out, data)
	return base64.StdEncoding.EncodeToString(out)
}

func TestDecryptCNL2_ZeroPaddedPayload(t *testing.T) {
	const key = "31323334353637383930393837363534"
	plain := "https://rapidgator.net/file/a/x.part1.rar.html\r\nhttps://rapidgator.net/file/b/x.part2.rar.html"
	got, err := decryptCNL2(encryptZeroPadded(t, plain, key), key)
	if err != nil {
		t.Fatalf("decryptCNL2: %v", err)
	}
	if string(got) != plain {
		t.Fatalf("got %q, want %q", got, plain)
	}
}

func TestDecryptCNL2_BlockAlignedZeroPadPayload(t *testing.T) {
	const key = "31323334353637383930393837363534"
	plain := "https://a.example/0123456789abcd" // exactly 32 bytes, no padding at all
	got, err := decryptCNL2(encryptZeroPadded(t, plain, key), key)
	if err != nil {
		t.Fatalf("decryptCNL2: %v", err)
	}
	if string(got) != plain {
		t.Fatalf("got %q", got)
	}
}

func TestCnlPackageName(t *testing.T) {
	rg := func(n string) string { return "https://rapidgator.net/file/abc/" + n + ".html" }
	cases := []struct {
		name, pkgField, source string
		urls                   []string
		want                   string
		provisional            bool
	}{
		{"explicit package field wins", "My.Release.2026", "https://filecrypt.cc/Container/X.html", []string{rg("a.part1.rar")}, "My.Release.2026", false},
		{"generic package field ignored", "Click'n'Load", "", []string{rg("Movie.2026.part1.rar"), rg("Movie.2026.part2.rar")}, "Movie.2026", false},
		{"link ID package field ignored", "Ab12Cd34Ef56Gh78", "", []string{rg("Movie.2026.part1.rar"), rg("Movie.2026.part2.rar")}, "Movie.2026", false},
		{"filecrypt source never names a release", "", "https://filecrypt.cc/Container/X.html", []string{rg("Movie.2026.part1.rar"), rg("Movie.2026.part2.rar")}, "Movie.2026", false},
		{"several releases: let AddLinks split", "", "https://filecrypt.cc/Container/X.html", []string{rg("a.part1.rar"), rg("b.part1.rar")}, "", false},
		{"single plain link: no package", "", "https://site.example/", []string{"https://cdn.example/file.iso"}, "", false},
		{"plain links fall back to source host", "", "https://site.example/page", []string{"https://cdn.example/1.iso", "https://cdn.example/2.mkv"}, "site.example", true},
		{"link ID field with file-ID URLs: host as placeholder", "Ab12Cd34Ef56Gh78", "https://site.example/page",
			[]string{"https://hoster.example/file/0a1b2c3d4e5f60718293a4b5c6d7e8f9", "https://hoster.example/file/9f8e7d6c5b4a39281706f5e4d3c2b1a0"}, "site.example", true},
		{"file-ID URLs without source: placeholder", "", "",
			[]string{"https://hoster.example/file/0a1b2c3d4e5f60718293a4b5c6d7e8f9", "https://hoster.example/file/9f8e7d6c5b4a39281706f5e4d3c2b1a0"}, "0a1b2c3d4e5f60718293a4b5c6d7e8f9", true},
		{"named plain files are not provisional", "", "", []string{"https://cdn.example/Show.S01E01.mkv", "https://cdn.example/Show.S01E02.mkv"}, "Show", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, provisional := cnlPackageName(c.pkgField, c.source, c.urls)
			if got != c.want || provisional != c.provisional {
				t.Errorf("cnlPackageName = %q, %v; want %q, %v", got, provisional, c.want, c.provisional)
			}
		})
	}
}

func TestLooksLikeID(t *testing.T) {
	cases := map[string]bool{
		"Ab12Cd34Ef56Gh78":                 true,
		"0a1b2c3d4e5f60718293a4b5c6d7e8f9": true,
		"Inception2010":                    false,
		"My.Release.2026":                  false,
		"Some Show S01E02 1080p":           false,
		"A1b2C3":                           false, // too short
		"Click'n'Load":                     false,
	}
	for name, want := range cases {
		if got := looksLikeID(name); got != want {
			t.Errorf("looksLikeID(%q) = %v, want %v", name, got, want)
		}
	}
}
