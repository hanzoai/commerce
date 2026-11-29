/** Move `delta` places through `count` images, wrapping at both ends. */
export const step = (index: number, delta: number, count: number): number =>
  count <= 0 ? 0 : (((index + delta) % count) + count) % count
