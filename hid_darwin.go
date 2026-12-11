//go:build darwin

package hid

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Pure-Go macOS IOKit + CoreFoundation HID backend using ebitengine/purego (CGO_ENABLED=0).
//
// Enumeration uses IOServiceGetMatchingServices("IOHIDDevice") + IOHIDDeviceCreate
// rather than IOHIDManagerOpen with a wildcard match so macOS TCC Input Monitoring
// is never triggered by keyboards or mice when discovering FIDO keys (0xF1D0).
var (
	darwinInitOnce sync.Once
	darwinInitErr  error

	cfStringCreateWithCString func(alloc uintptr, cStr string, encoding uint32) uintptr
	cfStringGetCString        func(str uintptr, buf *byte, bufSize int64, encoding uint32) bool
	cfNumberGetValue          func(num uintptr, theType int64, valPtr unsafe.Pointer) bool
	cfGetTypeID               func(cf uintptr) uintptr
	cfStringGetTypeID         func() uintptr
	cfNumberGetTypeID         func() uintptr
	cfRelease                 func(cf uintptr)
	cfRunLoopGetCurrent       func() uintptr
	cfRunLoopRunInMode        func(mode uintptr, seconds float64, returnAfterSourceHandled bool) int32
	cfRunLoopStop             func(rl uintptr)

	ioServiceMatching                      func(name string) uintptr
	ioServiceGetMatchingServices           func(mainPort uint32, matching uintptr, existing *uint32) int32
	ioIteratorNext                         func(iterator uint32) uint32
	ioObjectRelease                        func(object uint32) int32
	ioRegistryEntryGetRegistryEntryID      func(entry uint32, entryID *uint64) int32
	ioHIDDeviceCreate                      func(allocator uintptr, service uint32) uintptr
	ioHIDDeviceGetProperty                 func(device uintptr, key uintptr) uintptr
	ioHIDDeviceOpen                        func(device uintptr, options uint32) int32
	ioHIDDeviceClose                       func(device uintptr, options uint32) int32
	ioHIDDeviceSetReport                   func(device uintptr, reportType int32, reportID int64, report *byte, reportLength int64) int32
	ioHIDDeviceGetReport                   func(device uintptr, reportType int32, reportID int64, report *byte, reportLength *int64) int32
	ioHIDDeviceScheduleWithRunLoop         func(device, runLoop, mode uintptr)
	ioHIDDeviceUnscheduleFromRunLoop       func(device, runLoop, mode uintptr)
	ioHIDDeviceRegisterInputReportCallback func(device uintptr, report *byte, reportLength int64, callback, context uintptr)

	kCFRunLoopDefaultMode uintptr
	darwinInputCB         uintptr
	darwinDevices         sync.Map // uintptr handle -> *darwinDevice
	darwinNextHandle      atomic.Uintptr
)

const (
	kCFStringEncodingUTF8   = 0x08000100
	kCFNumberSInt32Type     = 3
	kIOHIDReportTypeOutput  = 1
	kIOHIDReportTypeFeature = 2
)

func initDarwinHID() error {
	darwinInitOnce.Do(func() {
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			darwinInitErr = fmt.Errorf("hid: load CoreFoundation: %w", err)
			return
		}
		iokit, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			darwinInitErr = fmt.Errorf("hid: load IOKit: %w", err)
			return
		}

		purego.RegisterLibFunc(&cfStringCreateWithCString, cf, "CFStringCreateWithCString")
		purego.RegisterLibFunc(&cfStringGetCString, cf, "CFStringGetCString")
		purego.RegisterLibFunc(&cfNumberGetValue, cf, "CFNumberGetValue")
		purego.RegisterLibFunc(&cfGetTypeID, cf, "CFGetTypeID")
		purego.RegisterLibFunc(&cfStringGetTypeID, cf, "CFStringGetTypeID")
		purego.RegisterLibFunc(&cfNumberGetTypeID, cf, "CFNumberGetTypeID")
		purego.RegisterLibFunc(&cfRelease, cf, "CFRelease")
		purego.RegisterLibFunc(&cfRunLoopGetCurrent, cf, "CFRunLoopGetCurrent")
		purego.RegisterLibFunc(&cfRunLoopRunInMode, cf, "CFRunLoopRunInMode")
		purego.RegisterLibFunc(&cfRunLoopStop, cf, "CFRunLoopStop")

		kCFRunLoopDefaultMode = cfStringCreateWithCString(0, "kCFRunLoopDefaultMode", kCFStringEncodingUTF8)

		purego.RegisterLibFunc(&ioServiceMatching, iokit, "IOServiceMatching")
		purego.RegisterLibFunc(&ioServiceGetMatchingServices, iokit, "IOServiceGetMatchingServices")
		purego.RegisterLibFunc(&ioIteratorNext, iokit, "IOIteratorNext")
		purego.RegisterLibFunc(&ioObjectRelease, iokit, "IOObjectRelease")
		purego.RegisterLibFunc(&ioRegistryEntryGetRegistryEntryID, iokit, "IORegistryEntryGetRegistryEntryID")
		purego.RegisterLibFunc(&ioHIDDeviceCreate, iokit, "IOHIDDeviceCreate")
		purego.RegisterLibFunc(&ioHIDDeviceGetProperty, iokit, "IOHIDDeviceGetProperty")
		purego.RegisterLibFunc(&ioHIDDeviceOpen, iokit, "IOHIDDeviceOpen")
		purego.RegisterLibFunc(&ioHIDDeviceClose, iokit, "IOHIDDeviceClose")
		purego.RegisterLibFunc(&ioHIDDeviceSetReport, iokit, "IOHIDDeviceSetReport")
		purego.RegisterLibFunc(&ioHIDDeviceGetReport, iokit, "IOHIDDeviceGetReport")
		purego.RegisterLibFunc(&ioHIDDeviceScheduleWithRunLoop, iokit, "IOHIDDeviceScheduleWithRunLoop")
		purego.RegisterLibFunc(&ioHIDDeviceUnscheduleFromRunLoop, iokit, "IOHIDDeviceUnscheduleFromRunLoop")
		purego.RegisterLibFunc(&ioHIDDeviceRegisterInputReportCallback, iokit, "IOHIDDeviceRegisterInputReportCallback")

		darwinInputCB = purego.NewCallback(func(ctxHandle uintptr, _ int32, _ uintptr, _ int32, _ uint32, report *byte, reportLen int64) uintptr {
			if reportLen <= 0 || report == nil {
				return 0
			}
			val, ok := darwinDevices.Load(ctxHandle)
			if !ok {
				return 0
			}
			d := val.(*darwinDevice)
			pkt := make([]byte, reportLen)
			copy(pkt, unsafe.Slice(report, reportLen))
			select {
			case d.inCh <- pkt:
			default:
			}
			return 0
		})
	})
	return darwinInitErr
}

type osBackend struct{}

func forEachDarwinHIDService(fn func(dev uintptr, info DeviceInfo) (keepDevice bool, stop bool)) error {
	if err := initDarwinHID(); err != nil {
		return err
	}
	matching := ioServiceMatching("IOHIDDevice")
	if matching == 0 {
		return fmt.Errorf("hid: IOServiceMatching(IOHIDDevice) failed")
	}
	var iter uint32
	// IOServiceGetMatchingServices consumes one reference to matching.
	if rc := ioServiceGetMatchingServices(0, matching, &iter); rc != 0 {
		return fmt.Errorf("hid: IOServiceGetMatchingServices failed: 0x%x", uint32(rc))
	}
	defer ioObjectRelease(iter)

	for {
		svc := ioIteratorNext(iter)
		if svc == 0 {
			break
		}
		var entryID uint64
		_ = ioRegistryEntryGetRegistryEntryID(svc, &entryID)
		dev := ioHIDDeviceCreate(0, svc)
		ioObjectRelease(svc)
		if dev == 0 {
			continue
		}
		info := darwinDeviceInfo(dev, entryID)
		keep, stop := fn(dev, info)
		if !keep {
			cfRelease(dev)
		}
		if stop {
			break
		}
	}
	return nil
}

func (osBackend) Enumerate() ([]DeviceInfo, error) {
	var out []DeviceInfo
	err := forEachDarwinHIDService(func(_ uintptr, info DeviceInfo) (bool, bool) {
		out = append(out, info)
		return false, false
	})
	return out, err
}

func (osBackend) Open(path string) (Device, error) {
	var target uintptr
	var targetInfo DeviceInfo
	err := forEachDarwinHIDService(func(dev uintptr, info DeviceInfo) (bool, bool) {
		if info.Path == path {
			target = dev
			targetInfo = info
			return true, true
		}
		return false, false
	})
	if err != nil {
		return nil, err
	}
	if target == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	if rc := ioHIDDeviceOpen(target, 0); rc != 0 {
		cfRelease(target)
		return nil, fmt.Errorf("%w: IOHIDDeviceOpen 0x%x", ErrPermission, uint32(rc))
	}

	handle := darwinNextHandle.Add(1)
	d := &darwinDevice{
		handle:   handle,
		dev:      target,
		info:     targetInfo,
		inCh:     make(chan []byte, 32),
		doneCh:   make(chan struct{}),
		loopDone: make(chan struct{}),
		inBuf:    make([]byte, max(targetInfo.InputReportLen, 64)),
	}
	darwinDevices.Store(handle, d)
	d.startReadLoop()
	return d, nil
}

func darwinDeviceInfo(dev uintptr, entryID uint64) DeviceInfo {
	vid := uint16(darwinIntProp(dev, "VendorID"))
	pid := uint16(darwinIntProp(dev, "ProductID"))
	usagePage := uint16(darwinIntProp(dev, "PrimaryUsagePage"))
	usage := uint16(darwinIntProp(dev, "PrimaryUsage"))
	inLen := int(darwinIntProp(dev, "MaxInputReportSize"))
	outLen := int(darwinIntProp(dev, "MaxOutputReportSize"))
	featLen := int(darwinIntProp(dev, "MaxFeatureReportSize"))
	if inLen <= 0 {
		inLen = 64
	}
	if outLen <= 0 {
		outLen = 64
	}
	path := fmt.Sprintf("iokit://%04x:%04x/%x/%x:%x", vid, pid, entryID, usagePage, usage)
	return DeviceInfo{
		Path:             path,
		VendorID:         vid,
		ProductID:        pid,
		UsagePage:        usagePage,
		Usage:            usage,
		Manufacturer:     darwinStrProp(dev, "Manufacturer"),
		Product:          darwinStrProp(dev, "Product"),
		Serial:           darwinStrProp(dev, "SerialNumber"),
		InputReportLen:   inLen,
		OutputReportLen:  outLen,
		FeatureReportLen: featLen,
	}
}

func darwinIntProp(dev uintptr, key string) int32 {
	k := cfStringCreateWithCString(0, key, kCFStringEncodingUTF8)
	if k == 0 {
		return 0
	}
	defer cfRelease(k)
	prop := ioHIDDeviceGetProperty(dev, k)
	if prop == 0 || cfGetTypeID(prop) != cfNumberGetTypeID() {
		return 0
	}
	var val int32
	if !cfNumberGetValue(prop, kCFNumberSInt32Type, unsafe.Pointer(&val)) {
		return 0
	}
	return val
}

func darwinStrProp(dev uintptr, key string) string {
	k := cfStringCreateWithCString(0, key, kCFStringEncodingUTF8)
	if k == 0 {
		return ""
	}
	defer cfRelease(k)
	prop := ioHIDDeviceGetProperty(dev, k)
	if prop == 0 || cfGetTypeID(prop) != cfStringGetTypeID() {
		return ""
	}
	buf := make([]byte, 256)
	if !cfStringGetCString(prop, &buf[0], int64(len(buf)), kCFStringEncodingUTF8) {
		return ""
	}
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

type darwinDevice struct {
	mu       sync.Mutex
	handle   uintptr
	dev      uintptr
	rl       uintptr
	closed   bool
	info     DeviceInfo
	inBuf    []byte
	inCh     chan []byte
	doneCh   chan struct{}
	loopDone chan struct{}
}

func (d *darwinDevice) startReadLoop() {
	ready := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(d.loopDone)

		rl := cfRunLoopGetCurrent()
		d.mu.Lock()
		d.rl = rl
		d.mu.Unlock()

		ioHIDDeviceRegisterInputReportCallback(d.dev, &d.inBuf[0], int64(len(d.inBuf)), darwinInputCB, d.handle)
		ioHIDDeviceScheduleWithRunLoop(d.dev, rl, kCFRunLoopDefaultMode)
		close(ready)

		for {
			select {
			case <-d.doneCh:
				ioHIDDeviceRegisterInputReportCallback(d.dev, &d.inBuf[0], int64(len(d.inBuf)), 0, 0)
				ioHIDDeviceUnscheduleFromRunLoop(d.dev, rl, kCFRunLoopDefaultMode)
				return
			default:
				cfRunLoopRunInMode(kCFRunLoopDefaultMode, 0.05, true)
			}
		}
	}()
	<-ready
}

func (d *darwinDevice) Info() DeviceInfo { return d.info }

func (d *darwinDevice) Read(ctx context.Context, buf []byte) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-d.doneCh:
		return 0, ErrClosed
	case pkt := <-d.inCh:
		return copy(buf, pkt), nil
	}
}

func (d *darwinDevice) Write(ctx context.Context, report []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, ErrClosed
	}
	if len(report) == 0 {
		return 0, nil
	}
	var reportID int64
	payload := report
	if d.info.HasReportIDs {
		reportID = int64(report[0])
		payload = report[1:]
	}
	rc := ioHIDDeviceSetReport(d.dev, kIOHIDReportTypeOutput, reportID, &payload[0], int64(len(payload)))
	if rc != 0 {
		return 0, fmt.Errorf("hid: IOHIDDeviceSetReport failed: 0x%x", uint32(rc))
	}
	return len(report), nil
}

func (d *darwinDevice) GetFeatureReport(buf []byte) (int, error) {
	if len(buf) == 0 {
		return 0, fmt.Errorf("hid: empty feature report buffer")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, ErrClosed
	}
	reportID := int64(buf[0])
	if reportID == 0 {
		if len(buf) < 2 {
			return 0, fmt.Errorf("hid: feature report buffer too short")
		}
		reportLen := int64(len(buf) - 1)
		rc := ioHIDDeviceGetReport(d.dev, kIOHIDReportTypeFeature, 0, &buf[1], &reportLen)
		if rc != 0 {
			return 0, fmt.Errorf("hid: IOHIDDeviceGetReport failed: 0x%x", uint32(rc))
		}
		buf[0] = 0
		return int(reportLen) + 1, nil
	}
	reportLen := int64(len(buf))
	rc := ioHIDDeviceGetReport(d.dev, kIOHIDReportTypeFeature, reportID, &buf[0], &reportLen)
	if rc != 0 {
		return 0, fmt.Errorf("hid: IOHIDDeviceGetReport failed: 0x%x", uint32(rc))
	}
	return int(reportLen), nil
}

func (d *darwinDevice) SendFeatureReport(report []byte) (int, error) {
	if len(report) == 0 {
		return 0, fmt.Errorf("hid: empty feature report")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, ErrClosed
	}
	reportID := int64(report[0])
	payload := report
	if reportID == 0 {
		if len(report) < 2 {
			return 0, fmt.Errorf("hid: empty feature report payload")
		}
		payload = report[1:]
	}
	rc := ioHIDDeviceSetReport(d.dev, kIOHIDReportTypeFeature, reportID, &payload[0], int64(len(payload)))
	if rc != 0 {
		return 0, fmt.Errorf("hid: IOHIDDeviceSetReport failed: 0x%x", uint32(rc))
	}
	return len(report), nil
}

func (d *darwinDevice) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	close(d.doneCh)
	rl := d.rl
	d.mu.Unlock()

	if rl != 0 {
		cfRunLoopStop(rl)
	}
	<-d.loopDone
	darwinDevices.Delete(d.handle)

	ioHIDDeviceClose(d.dev, 0)
	cfRelease(d.dev)
	return nil
}
