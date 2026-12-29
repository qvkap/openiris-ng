package openiris

/*
#cgo CFLAGS: -I/usr/include/signal
#cgo LDFLAGS: -lsignal-protocol-c -lsqlite3 -lcrypto
#include <stdlib.h>
#include "omemo.h"
*/
import "C"

import (
	"unsafe"
)

type omemoHandle struct {
	ctx *C.OmemoContext
}

func newOmemoHandle(dbPath string) *omemoHandle {
	cPath := C.CString(dbPath)
	defer C.free(unsafe.Pointer(cPath))
	ctx := C.omemo_create(cPath)
	if ctx == nil {
		return nil
	}
	return &omemoHandle{ctx: ctx}
}

func (h *omemoHandle) Close() {
	if h != nil && h.ctx != nil {
		C.omemo_destroy(h.ctx)
		h.ctx = nil
	}
}

func (h *omemoHandle) DeviceID() uint32 {
	if h == nil || h.ctx == nil {
		return 0
	}
	return uint32(C.omemo_get_device_id(h.ctx))
}

func (h *omemoHandle) BuildBundleIQ(iqID string) string {
	if h == nil || h.ctx == nil {
		return ""
	}
	cID := C.CString(iqID)
	defer C.free(unsafe.Pointer(cID))
	buf := make([]byte, 24576)
	n := C.omemo_build_bundle_iq(h.ctx, cID, (*C.char)(unsafe.Pointer(&buf[0])), C.size_t(len(buf)))
	if n <= 0 {
		return ""
	}
	return string(buf[:n])
}

func (h *omemoHandle) BuildDevicelistIQ(iqID string, existingIDs []uint32) string {
	if h == nil || h.ctx == nil {
		return ""
	}
	cID := C.CString(iqID)
	defer C.free(unsafe.Pointer(cID))
	var idsPtr *C.uint32_t
	if len(existingIDs) > 0 {
		idsPtr = (*C.uint32_t)(unsafe.Pointer(&existingIDs[0]))
	}
	buf := make([]byte, 4096)
	n := C.omemo_build_devicelist_iq(h.ctx, cID, idsPtr, C.int(len(existingIDs)), (*C.char)(unsafe.Pointer(&buf[0])), C.size_t(len(buf)))
	if n <= 0 {
		return ""
	}
	return string(buf[:n])
}

func (h *omemoHandle) Decrypt(senderBareJID string, senderDeviceID uint32, keyB64 string, isPrekey bool, ivB64, payloadB64 string) (string, bool) {
	if h == nil || h.ctx == nil {
		return "", false
	}
	cSender := C.CString(senderBareJID)
	cKey := C.CString(keyB64)
	cIV := C.CString(ivB64)
	cPayload := C.CString(payloadB64)
	defer C.free(unsafe.Pointer(cSender))
	defer C.free(unsafe.Pointer(cKey))
	defer C.free(unsafe.Pointer(cIV))
	defer C.free(unsafe.Pointer(cPayload))

	out := make([]byte, 16384)
	ok := C.omemo_decrypt_message(
		h.ctx,
		cSender,
		C.uint32_t(senderDeviceID),
		cKey,
		C.bool(isPrekey),
		cIV,
		cPayload,
		(*C.char)(unsafe.Pointer(&out[0])),
		C.size_t(len(out)),
	)
	if !bool(ok) {
		return "", false
	}
	return C.GoString((*C.char)(unsafe.Pointer(&out[0]))), true
}
