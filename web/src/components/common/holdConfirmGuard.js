/**
 * Evaluates whether a moving pointer has drifted outside the safe hold-to-confirm area.
 * Protects touch interactions where implicit pointer capture suppresses `pointerleave`.
 */
export function isPointerOutsideHoldBounds({
  clientX,
  clientY,
  startX,
  startY,
  rect,
  slopPx = 10,
  maxDragPx = 36,
}) {
  if (!Number.isFinite(clientX) || !Number.isFinite(clientY)) {
    return false;
  }
  if (
    rect &&
    Number.isFinite(rect.left) &&
    Number.isFinite(rect.right) &&
    Number.isFinite(rect.top) &&
    Number.isFinite(rect.bottom) &&
    rect.right > rect.left &&
    rect.bottom > rect.top
  ) {
    if (
      clientX < rect.left - slopPx ||
      clientX > rect.right + slopPx ||
      clientY < rect.top - slopPx ||
      clientY > rect.bottom + slopPx
    ) {
      return true;
    }
  }
  if (Number.isFinite(startX) && Number.isFinite(startY)) {
    const dist = Math.hypot(clientX - startX, clientY - startY);
    if (dist > maxDragPx) {
      return true;
    }
  }
  return false;
}
