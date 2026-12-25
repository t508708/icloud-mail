<template>
  <el-popover
    placement="bottom-end"
    :width="340"
    trigger="click"
    popper-class="pool-public-status-popover"
  >
    <template #reference>
      <el-button plain :aria-label="t('poolSec.publicPopover.ariaBtn')">
        {{ t("poolSec.publicPopover.btn", {}, "对外状态页") }}
        <el-icon class="el-icon--right"><ArrowDown /></el-icon>
      </el-button>
    </template>

    <div class="pool-status-menu" role="region" :aria-label="t('poolSec.publicPopover.regionAria')">
      <div class="pool-status-menu__header">{{ t("poolSec.publicPopover.header") }}</div>
      <a
        :href="statusPageHref"
        target="_blank"
        rel="noopener noreferrer"
        class="pool-status-menu__item lg-crystal-subrow"
      >
        <div class="pool-status-menu__title">
          {{ t("poolSec.publicPopover.statusTitle", {}, "查看对外服务状态页") }} (<code>{{ statusPageHref }}</code>)
        </div>
        <p class="pool-status-menu__desc">
          {{ t("poolSec.publicPopover.statusDesc", {}, "向外部调用方公开展示服务健康度与库存水位，不含主号隐私") }}
        </p>
      </a>
      <a
        :href="changelogRssHref"
        target="_blank"
        rel="noopener noreferrer"
        class="pool-status-menu__item lg-crystal-subrow"
      >
        <div class="pool-status-menu__title">
          {{ t("poolSec.publicPopover.rssTitle", {}, "状态公告 RSS 订阅源") }} (<code>{{ changelogRssHref }}</code>)
        </div>
        <p class="pool-status-menu__desc">
          {{ t("poolSec.publicPopover.rssDesc", {}, "供外部系统通过 RSS 订阅故障与恢复通知") }}
        </p>
      </a>
    </div>
  </el-popover>
</template>

<script setup>
import { ArrowDown } from "@element-plus/icons-vue";
import { useI18n } from "../../i18n/index.js";
import { buildAppPublicPath } from "../../utils/runtimePath.js";

const { t } = useI18n();
const statusPageHref = buildAppPublicPath("/status");
const changelogRssHref = buildAppPublicPath("/status/changelog.xml");
</script>

<style scoped>
.pool-status-menu {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.pool-status-menu__header {
  font-size: 12px;
  font-weight: 700;
  color: var(--text-secondary);
  padding: 0 4px 2px;
}
.pool-status-menu__item {
  display: block;
  padding: 8px 10px;
  border-radius: 10px;
  border: 1px solid var(--border);
  text-decoration: none;
  transition: border-color 0.16s ease, background-color 0.16s ease;
}
.pool-status-menu__item:hover {
  border-color: var(--accent, var(--primary));
  background: var(--row-hover, var(--primary-soft));
}
.pool-status-menu__title {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
  margin-bottom: 3px;
}
.pool-status-menu__desc {
  margin: 0;
  font-size: 12px;
  line-height: 1.45;
  color: var(--text-secondary);
}
</style>
