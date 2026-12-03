/**
 * Products for these ids, by id, asked `size` ids at a time. Only a product
 * whose id was asked for is kept: a catalogue that ignores the filter must not
 * hand back a product for an id nobody named. `complete` is false when any page
 * could not be read (it threw, or answered null: the catalogue could not be
 * asked at all), so a caller never reads "not in the catalogue" into "the
 * catalogue was not reached".
 */
export async function byIds<P extends { id?: string | null }>(
  ids: string[],
  size: number,
  page: (chunk: string[]) => Promise<P[] | null>
): Promise<{ products: Map<string, P>; complete: boolean }> {
  const products = new Map<string, P>()
  let complete = true
  for (let i = 0; i < ids.length; i += size) {
    const chunk = ids.slice(i, i + size)
    try {
      const found = await page(chunk)
      if (!found) {
        complete = false
        continue
      }
      for (const p of found) if (p.id && chunk.includes(p.id)) products.set(p.id, p)
    } catch {
      complete = false
    }
  }
  return { products, complete }
}
