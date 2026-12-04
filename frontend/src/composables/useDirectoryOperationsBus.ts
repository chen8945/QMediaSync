type SubmittedListener = (operationId: number) => void
type CompletedListener = () => void

const submittedListeners = new Set<SubmittedListener>()
const completedListeners = new Set<CompletedListener>()

export function emitDirectoryOperationSubmitted(operationId: number): void {
  for (const listener of [...submittedListeners]) {
    listener(operationId)
  }
}

export function onDirectoryOperationSubmitted(listener: SubmittedListener): () => void {
  submittedListeners.add(listener)
  return () => {
    submittedListeners.delete(listener)
  }
}

export function emitDirectoryOperationCompleted(): void {
  for (const listener of [...completedListeners]) {
    listener()
  }
}

export function onDirectoryOperationCompleted(listener: CompletedListener): () => void {
  completedListeners.add(listener)
  return () => {
    completedListeners.delete(listener)
  }
}

export function resetDirectoryOperationsBus(): void {
  submittedListeners.clear()
  completedListeners.clear()
}
