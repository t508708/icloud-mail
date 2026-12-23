const DIGIT_RE = /^[0-9]$/;

export function parseComparableNumber(raw) {
  if (typeof raw === "number" && Number.isFinite(raw)) return raw;
  const cleaned = String(raw ?? "").replace(/[^0-9.-]/g, "");
  if (!cleaned) return Number.NaN;
  const n = Number(cleaned);
  return Number.isFinite(n) ? n : Number.NaN;
}

/**
 * Splits a formatted numeric string into right-aligned stable slots so least-significant
 * digits preserve their slot keys when magnitude grows (e.g. "999" -> "1,000").
 */
export function tokenizeRollingValue(raw) {
  const text = raw === null || raw === undefined ? "" : String(raw);
  const chars = Array.from(text);
  let digitRankFromRight = 0;
  let sepRankFromRight = 0;
  const out = new Array(chars.length);
  for (let i = chars.length - 1; i >= 0; i -= 1) {
    const ch = chars[i];
    const isDigit = DIGIT_RE.test(ch);
    const key = isDigit ? `d-${digitRankFromRight++}` : `s-${sepRankFromRight++}`;
    out[i] = { key, char: ch, isDigit };
  }
  return out;
}

export function diffRollingSlots(prevRaw, nextRaw) {
  const prevSlots = tokenizeRollingValue(prevRaw);
  const nextSlots = tokenizeRollingValue(nextRaw);
  const prevMap = new Map(prevSlots.map((slot) => [slot.key, slot.char]));
  const prevNum = parseComparableNumber(prevRaw);
  const nextNum = parseComparableNumber(nextRaw);
  const direction = Number.isFinite(prevNum) && Number.isFinite(nextNum) && nextNum < prevNum ? "down" : "up";
  let changedCount = 0;

  const slots = nextSlots.map((slot) => {
    const prevChar = prevMap.get(slot.key);
    const changed = slot.isDigit && prevChar !== undefined && prevChar !== slot.char;
    if (changed) changedCount += 1;
    return {
      ...slot,
      prevChar: changed ? prevChar : null,
      rolling: changed,
      direction,
    };
  });

  return { slots, changedCount, direction };
}
