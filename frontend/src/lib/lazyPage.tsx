import { use } from 'react'
import type { ComponentType } from 'react'

/** A page whose code is fetched when it is first wanted rather than at sign-in. */
export type LazyPage<P extends object> = ComponentType<P> & { preload: () => Promise<void> }

/**
 * lazyPage is `React.lazy` with two differences a navigation can feel.
 *
 * A page that has already been fetched renders at once. `React.lazy` suspends on
 * its first render whatever it holds, so a preloaded page would still have cost
 * a frame of nothing.
 *
 * And a preload that fails costs nothing: it is a guess made while the network
 * was doing something else, so the page is simply asked for again when somebody
 * goes there. Only that second failure is theirs to see.
 */
export function lazyPage<P extends object>(load: () => Promise<ComponentType<P>>): LazyPage<P> {
  let loaded: ComponentType<P> | null = null
  let wanted: Promise<ComponentType<P>> | null = null

  const fetchPage = () =>
    load().then((page) => {
      loaded = page
      return page
    })

  function Page(props: P) {
    const Loaded = loaded ?? use((wanted ??= fetchPage()))
    return <Loaded {...props} />
  }

  Page.preload = async () => {
    if (loaded) return
    await fetchPage().then(
      () => undefined,
      () => undefined,
    )
  }
  return Page
}
