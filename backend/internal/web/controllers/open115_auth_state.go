package controllers

import (
	"fmt"
	"sync"
	"time"

	v115open "qmediasync/internal/cloud/v115/openapi"
)

const (
	open115AuthStateTTL      = 300
	maxOpen115AuthStateItems = 512
)

type open115AuthState struct {
	AccountId       uint
	AuthorizationID string
	CodeData        *v115open.QrCodeDataReturn
	CreatedAt       int64
	LastStatus      v115open.QrCodeScanStatus
	TokenSaved      bool
	Committing      bool
}

var open115AuthStates = struct {
	sync.RWMutex
	items map[string]*open115AuthState
}{items: map[string]*open115AuthState{}}

func open115AuthStateKey(accountId uint, uid string) string {
	return fmt.Sprintf("%d:%s", accountId, uid)
}

func sweepAndBoundOpen115AuthStatesLocked(now int64, incomingKey string) {
	for key, state := range open115AuthStates.items {
		if !state.Committing && now-state.CreatedAt > open115AuthStateTTL {
			delete(open115AuthStates.items, key)
		}
	}
	if _, exists := open115AuthStates.items[incomingKey]; exists {
		return
	}
	for len(open115AuthStates.items) >= maxOpen115AuthStateItems {
		var oldestKey string
		var oldestCreated int64
		first := true
		for key, state := range open115AuthStates.items {
			if state.Committing {
				continue
			}
			if first || state.CreatedAt < oldestCreated {
				oldestKey = key
				oldestCreated = state.CreatedAt
				first = false
			}
		}
		if first {
			break
		}
		delete(open115AuthStates.items, oldestKey)
	}
}

func saveOpen115AuthState(accountId uint, data *v115open.QrCodeDataReturn, authorizationID ...string) {
	open115AuthStates.Lock()
	defer open115AuthStates.Unlock()
	authID := ""
	if len(authorizationID) > 0 {
		authID = authorizationID[0]
	}
	now := time.Now().Unix()
	key := open115AuthStateKey(accountId, data.Uid)
	sweepAndBoundOpen115AuthStatesLocked(now, key)
	open115AuthStates.items[key] = &open115AuthState{
		AccountId:       accountId,
		AuthorizationID: authID,
		CodeData:        data,
		CreatedAt:       now,
		LastStatus:      v115open.QrCodeScanStatusNotScanned,
	}
}

func getOpen115AuthState(accountId uint, uid string) (*open115AuthState, bool) {
	open115AuthStates.Lock()
	defer open115AuthStates.Unlock()
	key := open115AuthStateKey(accountId, uid)
	state, ok := open115AuthStates.items[key]
	if !ok {
		return nil, false
	}
	if !state.Committing && time.Now().Unix()-state.CreatedAt > open115AuthStateTTL {
		delete(open115AuthStates.items, key)
		return nil, false
	}
	return state, true
}

func deleteOpen115AuthState(accountId uint, uid string) {
	open115AuthStates.Lock()
	defer open115AuthStates.Unlock()
	delete(open115AuthStates.items, open115AuthStateKey(accountId, uid))
}

func deleteOpen115AuthStatesForAuthorization(accountId uint, authorizationID string) {
	open115AuthStates.Lock()
	defer open115AuthStates.Unlock()
	for key, state := range open115AuthStates.items {
		if state.AccountId == accountId && state.AuthorizationID == authorizationID {
			delete(open115AuthStates.items, key)
		}
	}
}

func deleteOpen115AuthStatesForAccount(accountId uint) {
	open115AuthStates.Lock()
	defer open115AuthStates.Unlock()
	for key, state := range open115AuthStates.items {
		if state.AccountId == accountId {
			delete(open115AuthStates.items, key)
		}
	}
}

func markOpen115AuthTokenSaving(accountId uint, uid string) bool {
	open115AuthStates.Lock()
	defer open115AuthStates.Unlock()
	state, ok := open115AuthStates.items[open115AuthStateKey(accountId, uid)]
	if !ok || state.TokenSaved {
		return false
	}
	state.TokenSaved = true
	return true
}

func resetOpen115AuthTokenSaving(accountId uint, uid string) {
	open115AuthStates.Lock()
	defer open115AuthStates.Unlock()
	if state, ok := open115AuthStates.items[open115AuthStateKey(accountId, uid)]; ok && !state.Committing {
		state.TokenSaved = false
	}
}

func setOpen115AuthLastStatus(accountId uint, uid string, status v115open.QrCodeScanStatus) {
	open115AuthStates.Lock()
	defer open115AuthStates.Unlock()
	if state, ok := open115AuthStates.items[open115AuthStateKey(accountId, uid)]; ok {
		state.LastStatus = status
	}
}

// commitOpen115AuthState 将最终写入与状态失效串行化。
// 持锁期间仅校验与标记 committing，在锁外执行持久化回调后再根据结果清理或回退。
func commitOpen115AuthState(accountId uint, uid string, commit func() bool) bool {
	key := open115AuthStateKey(accountId, uid)
	open115AuthStates.Lock()
	state, ok := open115AuthStates.items[key]
	if !ok || !state.TokenSaved || state.Committing {
		open115AuthStates.Unlock()
		return false
	}
	if time.Now().Unix()-state.CreatedAt > open115AuthStateTTL {
		delete(open115AuthStates.items, key)
		open115AuthStates.Unlock()
		return false
	}
	state.Committing = true
	open115AuthStates.Unlock()

	committed := false
	defer func() {
		open115AuthStates.Lock()
		if current, exists := open115AuthStates.items[key]; exists && current == state {
			if committed {
				delete(open115AuthStates.items, key)
			} else {
				current.Committing = false
			}
		}
		open115AuthStates.Unlock()
	}()

	committed = commit()
	return committed
}
