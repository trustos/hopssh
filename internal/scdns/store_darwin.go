//go:build darwin && !ios

package scdns

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"
)

// The calls go to SystemConfiguration without cgo, which the release builds
// have off: dlopen and dlsym the way golang.org/x/sys calls libSystem, the
// rest by the addresses those give. Importing the frameworks' functions the
// same way would not link where cgo is on (the race detector): only cgo can
// tell that linker about a framework.

//go:linkname syscall6 syscall.syscall6
func syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err uintptr)

//go:cgo_import_dynamic scdns_dlopen dlopen "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic scdns_dlsym dlsym "/usr/lib/libSystem.B.dylib"

// The addresses of the jumps in store_darwin.s.
var addrDlopen, addrDlsym uintptr

// The functions, once load succeeded.
var (
	addrSCDynamicStoreCreate            uintptr
	addrSCDynamicStoreAddTemporaryValue uintptr
	addrSCDynamicStoreCopyValue         uintptr
	addrSCDynamicStoreRemoveValue       uintptr
	addrSCError                         uintptr
	addrCFStringCreateWithBytes         uintptr
	addrCFDataCreate                    uintptr
	addrCFPropertyListCreateWithData    uintptr
	addrCFEqual                         uintptr
	addrCFRelease                       uintptr
)

var load = sync.OnceValue(func() error {
	for _, f := range []struct {
		framework string
		funcs     map[string]*uintptr
	}{
		{"SystemConfiguration", map[string]*uintptr{
			"SCDynamicStoreCreate":            &addrSCDynamicStoreCreate,
			"SCDynamicStoreAddTemporaryValue": &addrSCDynamicStoreAddTemporaryValue,
			"SCDynamicStoreCopyValue":         &addrSCDynamicStoreCopyValue,
			"SCDynamicStoreRemoveValue":       &addrSCDynamicStoreRemoveValue,
			"SCError":                         &addrSCError,
		}},
		{"CoreFoundation", map[string]*uintptr{
			"CFStringCreateWithBytes":      &addrCFStringCreateWithBytes,
			"CFDataCreate":                 &addrCFDataCreate,
			"CFPropertyListCreateWithData": &addrCFPropertyListCreateWithData,
			"CFEqual":                      &addrCFEqual,
			"CFRelease":                    &addrCFRelease,
		}},
	} {
		path := "/System/Library/Frameworks/" + f.framework + ".framework/" + f.framework
		lib := withBytes(append([]byte(path), 0), func(p, _ uintptr) uintptr { return call(addrDlopen, p, rtldLazy) })
		if lib == 0 {
			return errors.New("load " + path)
		}
		for name, addr := range f.funcs {
			*addr = withBytes(append([]byte(name), 0), func(p, _ uintptr) uintptr { return call(addrDlsym, lib, p) })
			if *addr == 0 {
				return errors.New("no " + name + " in " + path)
			}
		}
	}
	return nil
})

const (
	rtldLazy      = 1
	utf8Encoding  = 0x08000100 // kCFStringEncodingUTF8
	scErrNoAccess = 1003       // kSCStatusAccessError
)

func call(fn uintptr, args ...uintptr) uintptr {
	var a [6]uintptr
	copy(a[:], args)
	r, _, _ := syscall6(fn, a[0], a[1], a[2], a[3], a[4], a[5])
	return r
}

// truth is a Boolean result: one byte, the rest of the register is not set.
func truth(r uintptr) bool { return r&0xff != 0 }

func release(ref uintptr) {
	if ref != 0 {
		call(addrCFRelease, ref)
	}
}

// withBytes calls f with the address of b, which stays where it is meanwhile.
func withBytes(b []byte, f func(p, n uintptr) uintptr) uintptr {
	if len(b) == 0 {
		return 0
	}
	var pin runtime.Pinner
	pin.Pin(&b[0])
	defer pin.Unpin()
	return f(uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
}

func cfString(s string) uintptr {
	return withBytes([]byte(s), func(p, n uintptr) uintptr {
		return call(addrCFStringCreateWithBytes, 0, p, n, utf8Encoding, 0)
	})
}

// scError is the error of the last call on this thread. The caller has the
// thread locked.
func scError(what string) error {
	switch code := int32(call(addrSCError)); code {
	case scErrNoAccess:
		return fmt.Errorf("%s: not permitted (root is needed)", what)
	default:
		return fmt.Errorf("%s: SystemConfiguration error %d", what, code)
	}
}

// dynamicStore holds the session the entry lives as long as.
type dynamicStore struct {
	session uintptr // SCDynamicStoreRef
	key     uintptr // CFStringRef, of the entry put last
	value   uintptr // CFDictionaryRef, the same
}

func systemStore() store { return &dynamicStore{} }

func entryKey(service string) string {
	return "State:/Network/Service/" + service + "/DNS"
}

// entryValue is the entry as a property list. The order is an integer:
// configd ignores anything else. ConfirmedServiceID is what Tailscale's has
// too: the entry stands for a service of its own.
func entryValue(e Entry) []byte {
	var b bytes.Buffer
	text := func(s string) { _ = xml.EscapeText(&b, []byte(s)) }
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict>`)
	b.WriteString(`<key>ServerAddresses</key><array><string>`)
	text(e.Server.String())
	b.WriteString(`</string></array><key>InterfaceName</key><string>`)
	text(e.Iface)
	b.WriteString(`</string><key>ConfirmedServiceID</key><string>`)
	text(e.Service)
	b.WriteString(`</string><key>SupplementalMatchDomains</key><array><string></string></array>`)
	fmt.Fprintf(&b, `<key>SupplementalMatchOrders</key><array><integer>%d</integer></array>`, e.Order)
	b.WriteString(`</dict></plist>`)
	return b.Bytes()
}

func (s *dynamicStore) has() (bool, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if s.session == 0 || s.key == 0 {
		return false, nil
	}
	cur := call(addrSCDynamicStoreCopyValue, s.session, s.key)
	if cur == 0 {
		return false, nil
	}
	defer release(cur)
	return truth(call(addrCFEqual, cur, s.value)), nil
}

func (s *dynamicStore) put(e Entry) error {
	if !e.Server.IsValid() || e.Iface == "" || e.Service == "" {
		return fmt.Errorf("incomplete entry %+v", e)
	}
	if err := load(); err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	key := cfString(entryKey(e.Service))
	data := withBytes(entryValue(e), func(p, n uintptr) uintptr { return call(addrCFDataCreate, 0, p, n) })
	var value uintptr
	if data != 0 {
		value = call(addrCFPropertyListCreateWithData, 0, data, 0, 0, 0)
	}
	release(data)
	if key == 0 || value == 0 {
		release(key)
		release(value)
		return errors.New("the entry could not be encoded")
	}
	err := s.add(key, value)
	if err != nil {
		// configd started anew, and this session is of the one before.
		s.close()
		err = s.add(key, value)
	}
	if err != nil {
		release(key)
		release(value)
		return err
	}
	release(s.key)
	release(s.value)
	s.key, s.value = key, value
	return nil
}

func (s *dynamicStore) add(key, value uintptr) error {
	if s.session == 0 {
		name := cfString("hopssh")
		s.session = call(addrSCDynamicStoreCreate, 0, name, 0, 0)
		release(name)
		if s.session == 0 {
			return scError("open the configuration store")
		}
	}
	// Of another process, or of a session that just ended: an add fails
	// while the key is there.
	call(addrSCDynamicStoreRemoveValue, s.session, key)
	if !truth(call(addrSCDynamicStoreAddTemporaryValue, s.session, key, value)) {
		return scError("add the DNS entry")
	}
	return nil
}

// close ends the session, and with it the entry.
func (s *dynamicStore) close() {
	release(s.session)
	s.session = 0
}

// drop ends the session too: whatever the removal says, configd takes the
// entry away with it.
func (s *dynamicStore) drop(service string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if s.session == 0 {
		return nil
	}
	key := cfString(entryKey(service))
	if key != 0 {
		call(addrSCDynamicStoreRemoveValue, s.session, key)
	}
	release(key)
	s.close()
	return nil
}
