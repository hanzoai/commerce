module.exports = {
  plugins: {
    // Tailwind 4 inlines @import itself and prefixes through Lightning CSS, so
    // postcss-import and autoprefixer are not part of the chain.
    "@tailwindcss/postcss": {},
  },
}
