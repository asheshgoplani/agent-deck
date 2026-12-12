// linkSafety.js -- shared guard against bidi, C1, C0, and line-separator
// control characters in displayed links and link targets.
//
// Characters neutralised (all BMP, <= U+2069):
//   - C0 controls: U+0000-U+001F and DEL U+007F
//   - C1 controls: U+0080-U+009F
//   - Unicode line/paragraph separators: U+2028-U+2029 (matches UNSAFE_PATH_CHARS)
//   - Bidi formatting controls: ALM U+061C, LRM/RLM U+200E-U+200F,
//     embeddings/overrides U+202A-U+202E, isolates U+2066-U+2069
//
// Legitimate IDN characters, Unicode paths, ZWJ/ZWNJ, and normal RTL letters
// (Arabic, Hebrew, etc.) are untouched.
export const UNSAFE_LINK_CHARS =
  /[\u0000-\u001f\u007f-\u009f\u061c\u200e\u200f\u2028-\u202e\u2066-\u2069]/

const UNSAFE_LINK_CHARS_GLOBAL =
  /[\u0000-\u001f\u007f-\u009f\u061c\u200e\u200f\u2028-\u202e\u2066-\u2069]/g

const BIDI_CONTROL_CHARS = /[\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/
const BIDI_CONTROL_CHARS_GLOBAL = /[\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/g

const escapeCodeUnit = (ch) =>
  '\\u' + ch.charCodeAt(0).toString(16).padStart(4, '0')

export function hasUnsafeLinkChars(text) {
  return UNSAFE_LINK_CHARS.test(String(text == null ? '' : text))
}

// Replaces each unsafe control or bidi character with its explicit \uXXXX
// escape so hostile targets or labels cannot visually reorder or inject
// control sequences when shown to the user.
export function escapeUnsafeLinkChars(text) {
  const s = String(text == null ? '' : text)
  if (!UNSAFE_LINK_CHARS.test(s)) return s
  return s.replace(UNSAFE_LINK_CHARS_GLOBAL, escapeCodeUnit)
}

// Replaces only Unicode bidi formatting controls (without touching normal
// whitespace such as tabs) so an override placed outside a link token cannot
// visually reorder an adjacent anchor.
export function escapeBidiChars(text) {
  const s = String(text == null ? '' : text)
  if (!BIDI_CONTROL_CHARS.test(s)) return s
  return s.replace(BIDI_CONTROL_CHARS_GLOBAL, escapeCodeUnit)
}
