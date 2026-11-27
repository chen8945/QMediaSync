package directoryops

import "context"

type admissionGate struct {
	token chan struct{}
	users int
}

// 每个目录只协调短提交；全局锁不包住 SQL 或许可等待。
func (service *Service) acquireAdmission(ctx context.Context, resource string) (func(), error) {
	service.mu.Lock()
	gate := service.gates[resource]
	if gate == nil {
		gate = &admissionGate{token: make(chan struct{}, 1)}
		service.gates[resource] = gate
	}
	gate.users++
	service.mu.Unlock()
	drop := func() {
		service.mu.Lock()
		gate.users--
		if gate.users == 0 {
			delete(service.gates, resource)
		}
		service.mu.Unlock()
	}
	select {
	case gate.token <- struct{}{}:
		return func() { <-gate.token; drop() }, nil
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	case <-service.ctx.Done():
		drop()
		return nil, service.ctx.Err()
	}
}
