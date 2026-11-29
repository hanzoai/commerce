import { listCollections } from "./collections"

export type MenuCollection = { id: string; handle: string; title: string }

/**
 * The store's collections as the shell shows them (menu, footer, home). One
 * read, one failure rule: a read that fails is `null`, so every surface says
 * "unavailable" rather than showing an empty list as if the store had none.
 */
export const listMenuCollections = (): Promise<MenuCollection[] | null> =>
  listCollections({ fields: "id,handle,title" })
    .then(({ collections }) =>
      collections.map(({ id, handle, title }) => ({ id, handle, title }))
    )
    .catch(() => null)
