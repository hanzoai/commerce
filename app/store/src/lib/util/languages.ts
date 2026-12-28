/** A language picker is a choice between languages. A store whose locales are
 *  all one language (en-IE, en-GB, en-US) offers none. */
export const offersLanguages = (
  locales: { code: string }[] | null | undefined
): boolean =>
  new Set((locales ?? []).map((l) => l.code.split(/[-_]/)[0].toLowerCase()))
    .size > 1
