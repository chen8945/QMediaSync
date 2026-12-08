import { afterEach, describe, expect, it } from 'vitest'
import { createQMediaSyncHashHistory, runWithoutHiddenScrollListeners } from '@/router/history'

const cleanups: Array<() => void> = []

afterEach(() => {
  while (cleanups.length > 0) {
    cleanups.pop()!()
  }
})

function installGlobalMock(name: 'document' | 'window' | 'location' | 'history', value: unknown) {
  const hasValue = Object.hasOwn(globalThis, name)
  const originalValue = (globalThis as Record<string, unknown>)[name]

  Object.defineProperty(globalThis, name, {
    value,
    configurable: true,
    writable: true,
  })

  cleanups.push(() => {
    if (hasValue) {
      Object.defineProperty(globalThis, name, {
        value: originalValue,
        configurable: true,
        writable: true,
      })
      return
    }

    Reflect.deleteProperty(globalThis, name)
  })
}

describe('createQMediaSyncHashHistory', () => {
  it('runWithoutHiddenScrollListeners skips visibilitychange listeners while creating history', () => {
    const addedEvents: string[] = []
    const documentMock = {
      addEventListener(this: unknown, type: string) {
        addedEvents.push(type)
        expect(this).toBe(documentMock)
      },
    }

    installGlobalMock('document', documentMock)

    const result = runWithoutHiddenScrollListeners(() => {
      document.addEventListener('visibilitychange', () => {})
      document.addEventListener('click', () => {})
      return 'history-created'
    })

    expect(result).toBe('history-created')
    expect(addedEvents).toEqual(['click'])
    expect(document.addEventListener).toBe(documentMock.addEventListener)
  })

  it('runWithoutHiddenScrollListeners skips pagehide listeners while creating history', () => {
    const addedEvents: string[] = []
    const windowMock = {
      addEventListener(this: unknown, type: string) {
        addedEvents.push(type)
        expect(this).toBe(windowMock)
      },
    }

    installGlobalMock('window', windowMock)

    const result = runWithoutHiddenScrollListeners(() => {
      window.addEventListener('pagehide', () => {})
      window.addEventListener('popstate', () => {})
      return 'history-created'
    })

    expect(result).toBe('history-created')
    expect(addedEvents).toEqual(['popstate'])
    expect(window.addEventListener).toBe(windowMock.addEventListener)
  })

  it('runWithoutHiddenScrollListeners restores patched listeners when factory throws', () => {
    const documentMock = {
      addEventListener() {},
    }
    const windowMock = {
      addEventListener() {},
    }

    installGlobalMock('document', documentMock)
    installGlobalMock('window', windowMock)

    expect(() =>
      runWithoutHiddenScrollListeners(() => {
        throw new Error('factory failed')
      }),
    ).toThrow(/factory failed/)
    expect(document.addEventListener).toBe(documentMock.addEventListener)
    expect(window.addEventListener).toBe(windowMock.addEventListener)
  })

  it('createQMediaSyncHashHistory keeps popstate and skips hidden scroll listeners', () => {
    const documentEvents: string[] = []
    const windowEvents: string[] = []
    const locationMock = {
      protocol: 'http:',
      host: 'example.local',
      pathname: '/',
      search: '',
      hash: '#/',
    }
    const historyMock = {
      state: null as unknown,
      length: 1,
      replaceState(this: { state: unknown }, state: unknown) {
        this.state = state
      },
      pushState(this: { state: unknown }, state: unknown) {
        this.state = state
      },
      go() {},
    }
    const documentMock = {
      querySelector() {
        return null
      },
      addEventListener(type: string) {
        documentEvents.push(type)
      },
      removeEventListener() {},
    }
    const windowMock = {
      history: historyMock,
      location: locationMock,
      addEventListener(type: string) {
        windowEvents.push(type)
      },
      removeEventListener() {},
    }

    installGlobalMock('document', documentMock)
    installGlobalMock('window', windowMock)
    installGlobalMock('location', locationMock)
    installGlobalMock('history', historyMock)

    createQMediaSyncHashHistory()

    expect(documentEvents).toEqual([])
    expect(windowEvents).toEqual(['popstate'])
  })
})
