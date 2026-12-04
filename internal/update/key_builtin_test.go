package update

import "testing"

// TestBuiltinReleaseKey: prr is built with exactly the one Ed25519 key in
// release-key.pub: without it every update is refused. (During a key
// rotation the file holds two; raise the count then.)
func TestBuiltinReleaseKey(t *testing.T) {
	keys, err := ParseKeys(releaseKeyPEM)
	if err != nil || len(keys) != 1 {
		t.Fatalf("release-key.pub: %d keys, %v; want exactly 1", len(keys), err)
	}
	if got := ReleaseKeys(); len(got) != 1 || !got[0].Equal(keys[0]) {
		t.Errorf("ReleaseKeys() = %d keys, want the key in release-key.pub", len(got))
	}
}
