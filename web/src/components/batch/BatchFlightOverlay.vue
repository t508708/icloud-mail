<template>
  <Teleport to="body">
    <div v-if="particles.length > 0" class="lg-batch-flight-layer" aria-hidden="true">
      <div
        v-for="item in particles"
        :key="item.id"
        class="lg-batch-flight-orb"
        :style="item.style"
        data-batch-flight-orb="true"
      >
        <span class="lg-batch-flight-orb__core" />
        <span class="lg-batch-flight-orb__badge lg-tabular">{{ item.badge }}</span>
      </div>
    </div>
  </Teleport>
</template>

<script setup>
import { onBeforeUnmount, reactive, watch } from "vue";
import { useBatchCenter } from "../../stores/batchCenter.js";

const batch = useBatchCenter();
const particles = reactive([]);
let pulseTarget = null;
let pulseTimer = null;

function clearPulse() {
  clearTimeout(pulseTimer);
  pulseTarget?.classList.remove("is-flight-arrived");
  pulseTarget = null;
  pulseTimer = null;
}

function prefersReducedMotion() {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") return false;
  return Boolean(window.matchMedia("(prefers-reduced-motion: reduce)").matches);
}

function pulseTargetElement(targetEl) {
  if (!targetEl || typeof targetEl.classList === "undefined") return;
  if (pulseTarget !== targetEl) clearPulse();
  else clearTimeout(pulseTimer);
  pulseTarget = targetEl;
  targetEl.classList.add("is-flight-arrived");
  pulseTimer = setTimeout(clearPulse, 560);
}

function resolveTargetRect() {
  if (typeof document === "undefined") return null;
  const el =
    document.querySelector('[data-batch-fly-target="true"]') ||
    document.querySelector(".topbar-batch-btn");
  if (!el) return null;
  const rect = el.getBoundingClientRect();
  if (rect.width <= 0 || rect.height <= 0) return null;
  return { el, x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 };
}

function launchFlight(payload) {
  if (typeof window === "undefined") return;
  const target = resolveTargetRect();
  if (!target) return;

  if (prefersReducedMotion()) {
    pulseTargetElement(target.el);
    return;
  }

  const startX = Number.isFinite(payload?.x) ? payload.x : window.innerWidth * 0.62;
  const startY = Number.isFinite(payload?.y) ? payload.y : window.innerHeight * 0.72;
  const endX = target.x;
  const endY = target.y;

  // Quadratic Bezier control point arcs upward-left for natural iOS parabolic motion
  const ctrlX = (startX + endX) * 0.5 - Math.min(120, Math.max(40, Math.abs(startX - endX) * 0.25));
  const ctrlY = Math.min(startY, endY) - Math.min(180, Math.max(72, Math.abs(startY - endY) * 0.34));

  const id = `flight-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
  const countNum = Number(payload?.count);
  const badge = Number.isFinite(countNum) && countNum > 0 ? `+${Math.min(countNum, 99)}` : "+1";
  const particle = reactive({
    rafId: null,
    id,
    badge,
    style: {
      transform: `translate3d(${startX}px, ${startY}px, 0) translate(-50%, -50%) scale(0.92)`,
      opacity: "0.96",
    },
  });
  particles.push(particle);

  const duration = 520;
  const startAt = performance.now();

  const step = (now) => {
    const rawT = Math.min(1, Math.max(0, (now - startAt) / duration));
    // Smooth ease-in-out cubic curve
    const t = rawT < 0.5 ? 4 * rawT * rawT * rawT : 1 - Math.pow(-2 * rawT + 2, 3) / 2;
    const inv = 1 - t;
    const x = inv * inv * startX + 2 * inv * t * ctrlX + t * t * endX;
    const y = inv * inv * startY + 2 * inv * t * ctrlY + t * t * endY;
    const scale = 0.88 + Math.sin(t * Math.PI) * 0.24 - t * 0.38;
    const opacity = rawT > 0.84 ? Math.max(0, 1 - (rawT - 0.84) / 0.16) : 1;

    if (rawT < 1) {
      particle.style.transform = `translate3d(${x.toFixed(1)}px, ${y.toFixed(1)}px, 0) translate(-50%, -50%) scale(${scale.toFixed(3)})`;
      particle.style.opacity = opacity.toFixed(3);
      particle.rafId = requestAnimationFrame(step);
    } else {
      particles.splice(particles.indexOf(particle), 1);
      pulseTargetElement(target.el);
    }
  };

  particle.rafId = requestAnimationFrame(step);
}

watch(
  () => batch.state.flightSeq,
  (seq, prev) => {
    if (!seq || seq === prev) return;
    launchFlight(batch.state.lastFlightPayload);
  },
);

onBeforeUnmount(() => {
  for (const particle of particles) cancelAnimationFrame(particle.rafId);
  clearPulse();
});
</script>

<style scoped>
.lg-batch-flight-layer {
  position: fixed;
  inset: 0;
  z-index: 4100;
  pointer-events: none;
  overflow: hidden;
  contain: layout style paint;
}

.lg-batch-flight-orb {
  position: fixed;
  top: 0;
  left: 0;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 5px 11px 5px 8px;
  border-radius: 999px;
  border: 1px solid rgba(255, 255, 255, 0.52);
  background: linear-gradient(135deg, rgba(37, 99, 235, 0.92), rgba(79, 70, 229, 0.88));
  color: #fff;
  font-size: 12px;
  font-weight: 700;
  box-shadow:
    0 10px 24px -6px rgba(37, 99, 235, 0.56),
    0 0 0 3px rgba(147, 197, 253, 0.24),
    inset 0 1px 1px rgba(255, 255, 255, 0.6);
  will-change: transform, opacity;
}

.lg-batch-flight-orb__core {
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: #e0f2fe;
  box-shadow: 0 0 8px rgba(224, 242, 254, 0.9);
}

.lg-batch-flight-orb__badge {
  line-height: 1;
}
</style>
