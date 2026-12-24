<template>
  <div class="app-brand lg-brand-glass">
    <span class="app-brand__mark lg-brand-mark" aria-hidden="true">
      <svg class="app-brand__mark-svg" width="100%" height="100%" viewBox="0 0 64 64" fill="none">
        <defs>
          <linearGradient :id="ids.bg" x1="8" y1="4" x2="56" y2="60" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stop-color="#38bdf8" />
            <stop offset="48%" stop-color="#2563eb" />
            <stop offset="100%" stop-color="#1d3b9a" />
          </linearGradient>
          <linearGradient :id="ids.dome" x1="32" y1="3" x2="32" y2="34" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stop-color="#ffffff" stop-opacity="0.46" />
            <stop offset="55%" stop-color="#e0f2fe" stop-opacity="0.12" />
            <stop offset="100%" stop-color="#ffffff" stop-opacity="0" />
          </linearGradient>
          <radialGradient :id="ids.caustic" cx="0.72" cy="0.88" r="0.56">
            <stop offset="0%" stop-color="#7dd3fc" stop-opacity="0.55" />
            <stop offset="100%" stop-color="#38bdf8" stop-opacity="0" />
          </radialGradient>
          <linearGradient :id="ids.rim" x1="12" y1="4" x2="52" y2="60" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stop-color="#ffffff" stop-opacity="0.75" />
            <stop offset="42%" stop-color="#bae6fd" stop-opacity="0.28" />
            <stop offset="100%" stop-color="#93c5fd" stop-opacity="0.48" />
          </linearGradient>
          <linearGradient :id="ids.env" x1="32" y1="19" x2="32" y2="47" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stop-color="#ffffff" stop-opacity="0.98" />
            <stop offset="100%" stop-color="#dbeafe" stop-opacity="0.90" />
          </linearGradient>
          <linearGradient :id="ids.flap" x1="32" y1="19" x2="32" y2="36" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stop-color="#ffffff" stop-opacity="0.99" />
            <stop offset="100%" stop-color="#bfdbfe" stop-opacity="0.84" />
          </linearGradient>
          <linearGradient :id="ids.fold" x1="15" y1="22" x2="49" y2="36" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stop-color="#2563eb" stop-opacity="0.78" />
            <stop offset="50%" stop-color="#1d4ed8" stop-opacity="0.92" />
            <stop offset="100%" stop-color="#0284c7" stop-opacity="0.78" />
          </linearGradient>
          <filter :id="ids.shadow" x="6" y="14" width="52" height="44" filterUnits="userSpaceOnUse" color-interpolation-filters="sRGB">
            <feDropShadow dx="0" dy="3.2" stdDeviation="2.8" flood-color="#0b1f52" flood-opacity="0.30" />
          </filter>
          <linearGradient :id="ids.spark" x1="46" y1="10" x2="56" y2="22" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stop-color="#ffffff" />
            <stop offset="100%" stop-color="#bae6fd" />
          </linearGradient>
        </defs>

        <rect x="3" y="3" width="58" height="58" rx="16" :fill="`url(#${ids.bg})`" />
        <rect x="3" y="3" width="58" height="58" rx="16" :fill="`url(#${ids.caustic})`" />
        <path d="M19 3.8H45C53.2 3.8 59.8 10.2 60.2 18.4C52.6 24.4 42.7 27.8 32 27.8C21.3 27.8 11.4 24.4 3.8 18.4C4.2 10.2 10.8 3.8 19 3.8Z" :fill="`url(#${ids.dome})`" />
        <rect x="3.75" y="3.75" width="56.5" height="56.5" rx="15.25" :stroke="`url(#${ids.rim})`" stroke-width="1.5" />

        <g :filter="`url(#${ids.shadow})`">
          <rect x="13" y="19.5" width="38" height="27.5" rx="7" :fill="`url(#${ids.env})`" />
          <path d="M15.2 44.4L26.2 34.4M48.8 44.4L37.8 34.4" stroke="#60a5fa" stroke-opacity="0.34" stroke-width="1.8" stroke-linecap="round" />
          <path d="M13.8 24.2C14.3 21.5 16.7 19.5 19.6 19.5H44.4C47.3 19.5 49.7 21.5 50.2 24.2L34.7 35.1C33.1 36.2 30.9 36.2 29.3 35.1L13.8 24.2Z" :fill="`url(#${ids.flap})`" />
          <path d="M16.2 23.6L29.7 33.2C31.1 34.2 32.9 34.2 34.3 33.2L47.8 23.6" :stroke="`url(#${ids.fold})`" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" />
          <rect x="13.6" y="20.1" width="36.8" height="26.3" rx="6.4" stroke="#ffffff" stroke-opacity="0.72" stroke-width="1.2" />
        </g>

        <path d="M49.5 9.2L51.1 13.7L55.6 15.3L51.1 16.9L49.5 21.4L47.9 16.9L43.4 15.3L47.9 13.7L49.5 9.2Z" :fill="`url(#${ids.spark})`" />
      </svg>
    </span>
    <span class="app-brand__copy">
      <strong>{{ displayTitle }}</strong>
      <small>{{ displaySubtitle }}</small>
    </span>
  </div>
</template>

<script>
let brandSvgSeq = 0;
</script>

<script setup>
import { computed } from "vue";
import { useI18n } from "../i18n/index.js";

const props = defineProps({
  title: { type: String, default: "" },
  subtitle: { type: String, default: "" },
});

const svgPrefix = `brand-im-${++brandSvgSeq}`;
const ids = {
  bg: `${svgPrefix}-bg`,
  dome: `${svgPrefix}-dome`,
  caustic: `${svgPrefix}-caustic`,
  rim: `${svgPrefix}-rim`,
  env: `${svgPrefix}-env`,
  flap: `${svgPrefix}-flap`,
  fold: `${svgPrefix}-fold`,
  shadow: `${svgPrefix}-shadow`,
  spark: `${svgPrefix}-spark`,
};

const { tt } = useI18n();
const displayTitle = computed(() => props.title || tt("隐私邮箱", "Hide My Email"));
const displaySubtitle = computed(() => props.subtitle || tt("收件与邮箱池", "Mail & Pool"));
</script>

<style scoped>
.app-brand.lg-brand-glass .app-brand__mark {
  background: transparent !important;
  border: none !important;
  padding: 0;
  border-radius: 0;
  box-shadow: none !important;
  overflow: visible;
}

.app-brand__mark-svg {
  display: block;
  width: 100%;
  height: 100%;
  filter: drop-shadow(0 5px 12px rgba(37, 99, 235, 0.28));
}
</style>

<style>
html:is(.dark, [data-theme="dark"]) .app-brand__mark-svg {
  filter: drop-shadow(0 6px 14px rgba(29, 78, 216, 0.42));
}
</style>
