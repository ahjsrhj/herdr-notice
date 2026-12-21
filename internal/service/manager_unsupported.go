//go:build !linux && !darwin && !windows

package service

import (
	"context"
	"runtime"
)

type unsupportedManager struct {
	platform Platform
}

func newPlatformManager(opts Options) (Manager, error) {
	return unsupportedManager{platform: Platform(runtime.GOOS)}, nil
}

func (m unsupportedManager) Install(context.Context) error {
	return ErrUnsupported
}

func (m unsupportedManager) Uninstall(context.Context) error {
	return ErrUnsupported
}

func (m unsupportedManager) Start(context.Context) error {
	return ErrUnsupported
}

func (m unsupportedManager) Stop(context.Context) error {
	return ErrUnsupported
}

func (m unsupportedManager) Restart(context.Context) error {
	return ErrUnsupported
}

func (m unsupportedManager) Status(context.Context) (ServiceStatus, error) {
	return ServiceStatus{Platform: m.platform, State: "unsupported"}, ErrUnsupported
}

func (m unsupportedManager) Platform() Platform {
	return m.platform
}
