package app

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

// protect encrypts b so that only this Windows user on this PC can read it.
func protect(b []byte) ([]byte, error) { return dpapi(b, windows.CryptProtectData) }

func unprotect(b []byte) ([]byte, error) {
	return dpapi(b, func(in *windows.DataBlob, _ *uint16, ent *windows.DataBlob, r uintptr, p *windows.CryptProtectPromptStruct, f uint32, out *windows.DataBlob) error {
		return windows.CryptUnprotectData(in, nil, ent, r, p, f, out)
	})
}

func dpapi(b []byte, do func(*windows.DataBlob, *uint16, *windows.DataBlob, uintptr, *windows.CryptProtectPromptStruct, uint32, *windows.DataBlob) error) ([]byte, error) {
	if len(b) == 0 {
		return nil, errors.New("app: nothing to protect")
	}
	in, out := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}, windows.DataBlob{}
	if err := do(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}
