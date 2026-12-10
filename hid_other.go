//go:build !linux && !darwin && !windows

package hid

type osBackend struct{}

func (osBackend) Enumerate() ([]DeviceInfo, error) { return nil, ErrUnsupported }
func (osBackend) Open(string) (Device, error)      { return nil, ErrUnsupported }
