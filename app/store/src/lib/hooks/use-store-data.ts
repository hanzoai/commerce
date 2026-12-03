import { useCallback, useEffect, useState } from "react"
import { subscribeCacheTag } from "@lib/data/cookies"
import { useRefreshVersion } from "@lib/router"

export type StoreDataState<T> = {
  data: T | undefined
  loading: boolean
  error: Error | null
  reload: () => void
}

export function useStoreData<T>(
  loader: () => Promise<T>,
  deps: readonly unknown[],
  tags: string[] = []
): StoreDataState<T> {
  const refreshVersion = useRefreshVersion()
  const [tick, setTick] = useState(0)
  const [state, setState] = useState<{
    data: T | undefined
    loading: boolean
    error: Error | null
  }>({
    data: undefined,
    loading: true,
    error: null,
  })

  const reload = useCallback(() => setTick((t) => t + 1), [])

  const tagKey = tags.join(",")
  useEffect(() => {
    if (!tagKey) return
    return subscribeCacheTag(tagKey.split(","), reload)
  }, [tagKey, reload])

  useEffect(() => {
    let active = true
    setState((prev) => ({ ...prev, loading: true, error: null }))
    loader()
      .then((data) => {
        if (!active) return
        setState({ data, loading: false, error: null })
      })
      .catch((err) => {
        if (!active) return
        setState((prev) => ({
          data: prev.data,
          loading: false,
          error: err instanceof Error ? err : new Error(String(err)),
        }))
      })
    return () => {
      active = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, tick, refreshVersion])

  return { ...state, reload }
}
