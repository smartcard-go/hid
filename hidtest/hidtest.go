// Package hidtest provides an in-memory USB HID bus and device emulator for
// testing code that uses github.com/smartcard-go/hid without hardware.
package hidtest

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/smartcard-go/hid"
)

// PacketHandler processes one outgoing HID report packet and returns zero or
// more incoming response packets queued for Read.
type PacketHandler func(report []byte) ([][]byte, error)

// FeatureHandler handles synchronous HID Feature Report exchanges.
type FeatureHandler interface {
	GetFeatureReport(buf []byte) (int, error)
	SendFeatureReport(report []byte) (int, error)
}

// Service is a thread-safe in-memory USB HID backend installed via [Use].
type Service struct {
	mu      sync.Mutex
	order   []string
	devices map[string]*fakeEntry
}

type fakeEntry struct {
	info    hid.DeviceInfo
	handler PacketHandler
	feature FeatureHandler
}

// Use installs a fresh in-memory HID [Service] as the default backend for the
// duration of t and restores the previous backend on cleanup.
func Use(t testing.TB) *Service {
	t.Helper()
	svc := &Service{
		devices: make(map[string]*fakeEntry),
	}
	prev := hid.SetDefaultBackend(svc)
	t.Cleanup(func() {
		hid.SetDefaultBackend(prev)
	})
	return svc
}

// AddDevice registers a virtual HID device with the service.
func (s *Service) AddDevice(info hid.DeviceInfo, handler PacketHandler) {
	s.AddFeatureDevice(info, handler, nil)
}

// AddFeatureDevice registers a virtual HID device supporting both interrupt
// reports and synchronous HID Feature Reports.
func (s *Service) AddFeatureDevice(info hid.DeviceInfo, handler PacketHandler, feature FeatureHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if info.InputReportLen == 0 {
		info.InputReportLen = 64
	}
	if info.OutputReportLen == 0 {
		info.OutputReportLen = 64
	}
	if _, exists := s.devices[info.Path]; !exists {
		s.order = append(s.order, info.Path)
	}
	s.devices[info.Path] = &fakeEntry{info: info, handler: handler, feature: feature}
}

// RemoveDevice unregisters the virtual HID device at path.
func (s *Service) RemoveDevice(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.devices, path)
	s.order = slices.DeleteFunc(s.order, func(p string) bool { return p == path })
}

// Enumerate implements hid.Backend.
func (s *Service) Enumerate() ([]hid.DeviceInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]hid.DeviceInfo, 0, len(s.order))
	for _, p := range s.order {
		if e, ok := s.devices[p]; ok {
			out = append(out, e.info)
		}
	}
	return out, nil
}

// Open implements hid.Backend.
func (s *Service) Open(path string) (hid.Device, error) {
	s.mu.Lock()
	e, ok := s.devices[path]
	s.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", hid.ErrNotFound, path)
	}
	return &fakeDevice{
		info:    e.info,
		handler: e.handler,
		feature: e.feature,
		inCh:    make(chan []byte, 256),
		doneCh:  make(chan struct{}),
	}, nil
}

type fakeDevice struct {
	mu      sync.Mutex
	info    hid.DeviceInfo
	handler PacketHandler
	feature FeatureHandler
	inCh    chan []byte
	doneCh  chan struct{}
	closed  bool
}

func (d *fakeDevice) Info() hid.DeviceInfo { return d.info }

func (d *fakeDevice) Read(ctx context.Context, buf []byte) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-d.doneCh:
		return 0, hid.ErrClosed
	case pkt := <-d.inCh:
		return copy(buf, pkt), nil
	}
}

func (d *fakeDevice) Write(ctx context.Context, report []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return 0, hid.ErrClosed
	}
	h := d.handler
	d.mu.Unlock()

	if h != nil {
		replies, err := h(bytes.Clone(report))
		if err != nil {
			return 0, err
		}
		for _, r := range replies {
			select {
			case d.inCh <- bytes.Clone(r):
			case <-d.doneCh:
				return 0, hid.ErrClosed
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}
	}
	return len(report), nil
}

func (d *fakeDevice) GetFeatureReport(buf []byte) (int, error) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return 0, hid.ErrClosed
	}
	f := d.feature
	d.mu.Unlock()
	if f == nil {
		return 0, hid.ErrUnsupported
	}
	return f.GetFeatureReport(buf)
}

func (d *fakeDevice) SendFeatureReport(report []byte) (int, error) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return 0, hid.ErrClosed
	}
	f := d.feature
	d.mu.Unlock()
	if f == nil {
		return 0, hid.ErrUnsupported
	}
	return f.SendFeatureReport(bytes.Clone(report))
}

func (d *fakeDevice) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	close(d.doneCh)
	return nil
}
