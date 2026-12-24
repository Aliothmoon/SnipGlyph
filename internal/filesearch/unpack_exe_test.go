package filesearch

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"testing"
)

// packedSample and packedELF are sampleExe() and "ELF-not-windows-pe" through pack_exe in build.py.
const (
	packedSample = "dc0100003ceed2e40026968e00078094fd83c46314b8a6989138633fe8a8e374c1b77f4a096b96c6ac41741cb83b3db3602aac7dad9fd40224de1b83374c637aa17e1cc881a94b9d6cd99ebf6961c1f34f977cf9de1778fe888fa7ffe93050eff16d4d59009f66a3c50437eccac4c8575f062e8b3ea69554ef008df0b9cb46d0bd468ba9523e10830ef1d6fc92e1cc020aed699ad4d5a8385665a327638443992f60f81b6ba531f2f1bd1489236d2e19324be949b3b2a25629f65eef9539857a89a5b55ceccd446ed2eab26be23d551c69540daf8773ddd48315acdf47db070a20c617bde41cf79feb57fc69bcc4"
	packedELF    = "12000000ab69f24b00229304d371a795ff18d245b9266c5a57a938f09e40dc8dfffec25000"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// sampleExe mixes near, far and ambiguous code offsets with plain bytes.
func sampleExe() []byte {
	exe := []byte("MZ\x90\x00")
	offset := func(v int32) { exe = binary.LittleEndian.AppendUint32(exe, uint32(v)) }
	for i := range int32(16) {
		exe = append(exe, 0xE8)
		offset(i*977%2000 - 1000)
		exe = append(exe, 0x48, 0x8D, 0x05)
		offset(300 - i)
		exe = append(exe, 0xE9)
		offset(0x7FFFFFF0 - i)
		exe = append(exe, 0xE8, 0, 0, byte(i%7), byte(i))
		for b := range i % 23 {
			exe = append(exe, byte(b))
		}
	}
	return exe
}

func TestUnpackExe(t *testing.T) {
	packed := unhex(t, packedSample)
	got, err := unpackExe(packed, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if want := sampleExe(); !bytes.Equal(got, want) {
		t.Fatalf("got %x\nwant %x", got, want)
	}
	if _, err := unpackExe(packed, 100); err == nil {
		t.Fatal("size limit ignored")
	}
}

func TestUnpackExeRejectsDamage(t *testing.T) {
	packed := unhex(t, packedSample)
	for i := range packed {
		if i == 8 {
			continue // the first byte of an LZMA stream carries no information
		}
		bad := bytes.Clone(packed)
		bad[i] ^= 0x10
		if got, err := unpackExe(bad, 1<<20); err == nil && !bytes.Equal(got, sampleExe()) {
			t.Fatalf("flipped byte %d accepted", i)
		}
	}
	for n := range len(packed) - 8 {
		if got, err := unpackExe(packed[:n], 1<<20); err == nil && !bytes.Equal(got, sampleExe()) {
			t.Fatalf("truncation to %d bytes accepted", n)
		}
	}
}
