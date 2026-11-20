package httpapi

import (
	"context"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/deviceregistry"
)

func (s *Server) partnerAuthorization(ctx context.Context, binding config.Binding) (time.Time, error) {
	if !deviceregistry.IsPartnerDevice(binding.DeviceID) {
		return time.Time{}, nil
	}
	if s.partnerDirectory != nil {
		return s.partnerDirectory.ServiceAuthorization(ctx, binding)
	}
	auth, ok := s.devices.(deviceregistry.PartnerAuthorizer)
	if !ok {
		return time.Time{}, deviceregistry.ErrServiceUnauthorized
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return auth.ServiceAuthorization(ctx, binding)
}

func (s *Session) partnerBinding() config.Binding {
	return config.Binding{TenantID: s.TenantID, ProductID: s.ProductID, DeviceID: s.DeviceID, RobotDeviceID: s.RobotDeviceID, SupportRequired: s.SupportRequired}
}

func (s *Session) checkPartnerAuthorization() bool {
	if _, err := s.server.partnerAuthorization(s.Context, s.partnerBinding()); err != nil {
		s.shutdownWithMediaReason("service_authorization_expired")
		return false
	}
	return true
}

func (s *Session) monitorPartnerAuthorization() {
	if !deviceregistry.IsPartnerDevice(s.DeviceID) {
		return
	}
	s.partnerMonitorOnce.Do(func() {
		go func() {
			for {
				deadline, err := s.server.partnerAuthorization(s.Context, s.partnerBinding())
				if err != nil {
					s.shutdownWithMediaReason("service_authorization_expired")
					return
				}
				wait := 5 * time.Second
				if !deadline.IsZero() && time.Until(deadline) < wait {
					wait = time.Until(deadline)
				}
				if wait < time.Millisecond {
					wait = time.Millisecond
				}
				timer := time.NewTimer(wait)
				select {
				case <-s.Context.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}()
	})
}
