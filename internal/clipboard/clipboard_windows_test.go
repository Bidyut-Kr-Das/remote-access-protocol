//go:build windows

package clipboard

import "testing"

func TestRealClipboardRoundTrip(t *testing.T) {
	prev, _ := get()
	defer set(prev)
	before := seq()
	if err := set("rap ✓"); err != nil {
		t.Fatal(err)
	}
	if got, err := get(); err != nil || got != "rap ✓" {
		t.Fatalf("got %q, %v", got, err)
	}
	if seq() == before {
		t.Fatal("sequence number did not advance")
	}
}

func TestPrivateTextIsNotRead(t *testing.T) {
	prev, _ := get()
	defer set(prev)
	for _, name := range []string{"ExcludeClipboardContentFromMonitorProcessing", "CanIncludeInClipboardHistory", "CanUploadToCloudClipboard"} {
		if err := set("secret"); err != nil {
			t.Fatal(err)
		}
		if err := open(); err != nil {
			t.Fatal(err)
		}
		h, _, _ := globalAlloc.Call(0x42, 4) // moveable, zeroed: DWORD 0
		r, _, e := setClipboard.Call(format(name), h)
		closeClipboard.Call()
		if r == 0 {
			t.Fatal(e)
		}
		if got, err := get(); got != "" || err != nil {
			t.Errorf("%s: read %q, %v", name, got, err)
		}
	}
}
