package types

import (
	"cmp"
	"slices"
	"sync"
)

type directoryWriteKey struct {
	accountID   uint
	directoryID string
}

type directoryWriteState struct {
	version uint64
	active  int
}

var (
	maxDirectoryWriteEntries = 4096
	directoryWrites          = struct {
		sync.Mutex
		sequence uint64
		states   map[directoryWriteKey]directoryWriteState
	}{states: make(map[directoryWriteKey]directoryWriteState)}
)

// DirectoryReadVersion 返回账号内指定目录的写入版本；未知位置的写入影响整个账号。
// 写入失败也改变版本，因为请求可能已经在远端执行。
func DirectoryReadVersion(accountID uint, directoryID string) (uint64, bool) {
	directoryWrites.Lock()
	defer directoryWrites.Unlock()
	account := directoryWrites.states[directoryWriteKey{accountID, ""}]
	directory := directoryWrites.states[directoryWriteKey{accountID, directoryID}]
	return max(account.version, directory.version), account.active == 0 && directory.active == 0
}

// BeginDirectoryWrite 标记账号指定目录（空串表示整账号范围）开始写入，返回结束回调。
func BeginDirectoryWrite(accountID uint, directoryID string) func() {
	key := directoryWriteKey{accountID, directoryID}
	update := func(delta int) {
		directoryWrites.Lock()
		defer directoryWrites.Unlock()
		directoryWrites.sequence++
		state := directoryWrites.states[key]
		state.version = directoryWrites.sequence
		state.active += delta
		directoryWrites.states[key] = state
		pruneDirectoryWritesLocked()
	}
	update(1)
	return func() { update(-1) }
}

func pruneDirectoryWritesLocked() {
	capLimit := max(maxDirectoryWriteEntries, 1)
	if len(directoryWrites.states) <= capLimit {
		return
	}
	type evictCandidate struct {
		key     directoryWriteKey
		version uint64
	}
	candidates := make([]evictCandidate, 0, len(directoryWrites.states))
	for k, st := range directoryWrites.states {
		if k.directoryID != "" && st.active == 0 {
			candidates = append(candidates, evictCandidate{key: k, version: st.version})
		}
	}
	if len(candidates) == 0 {
		return
	}
	slices.SortFunc(candidates, func(a, b evictCandidate) int {
		return cmp.Compare(a.version, b.version)
	})
	target := capLimit
	if capLimit >= 4 {
		target = max(capLimit*3/4, 1)
	}
	for _, cand := range candidates {
		if len(directoryWrites.states) <= target {
			break
		}
		accountKey := directoryWriteKey{accountID: cand.key.accountID, directoryID: ""}
		accountState := directoryWrites.states[accountKey]
		if cand.version > accountState.version {
			accountState.version = cand.version
		}
		directoryWrites.states[accountKey] = accountState
		delete(directoryWrites.states, cand.key)
	}
}
