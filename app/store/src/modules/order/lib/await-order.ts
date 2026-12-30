/**
 * An order paid on a hosted checkout is recorded when that checkout reports it,
 * which can be after the buyer is back. Read until it is there or the wait is up.
 */
export async function awaitOrder<T>(
  read: () => Promise<T | "pending">,
  {
    attempts = 30,
    every = 2000,
    stopped = (): boolean => false,
  }: { attempts?: number; every?: number; stopped?: () => boolean } = {}
): Promise<T | "pending"> {
  for (let i = 1; ; i++) {
    const got = await read()
    if (got !== "pending" || i >= attempts || stopped()) return got
    await new Promise((resolve) => setTimeout(resolve, every))
  }
}
