<template>
  <div class="inbox-viewer" :class="{ 'inbox-viewer--compact': compact }">
    <header v-if="alias" class="inbox-alias-bar lg-crystal-bar lg-conic-rim" :aria-label="t('inboxSec.viewer.aliasBarAria', {}, '当前邮箱信息')">
      <div class="inbox-alias-bar__identity">
        <div class="inbox-alias-bar__address-row">
          <strong class="inbox-alias-bar__address">{{ alias.address }}</strong>
          <el-tooltip :content="t('inboxSec.viewer.copyAddrTip', {}, '复制邮箱地址')" placement="top">
            <el-button size="small" text :icon="CopyDocument" :aria-label="t('inboxSec.viewer.copyAddrTip', {}, '复制邮箱地址')" @click="copyAddress">
              {{ t("inboxSec.viewer.copyBtn", {}, "复制") }}
            </el-button>
          </el-tooltip>
          <el-tag v-if="alias.label" size="small" type="info" effect="plain">{{ alias.label }}</el-tag>
          <el-tag v-if="aliasGroupName" size="small" effect="plain">{{ aliasGroupName }}</el-tag>
          <el-tag size="small" :type="mailTransportTagType" effect="light">{{ mailTransportLabel }}</el-tag>
          <el-tag v-if="!aliasEnabled || !accountEnabled" size="small" type="warning" effect="plain">
            {{ !accountEnabled ? t("inboxSec.viewer.accountDisabled", {}, "主号已停用") : t("inboxSec.viewer.aliasDisabled", {}, "邮箱已停用") }}
          </el-tag>
        </div>

        <div class="inbox-alias-bar__meta">
          <span v-if="accountEmail" class="inbox-alias-bar__meta-item">
            {{ t("inboxSec.viewer.parentAccountPrefix", {}, "主号：") }}
            <button type="button" class="inbox-inline-link" @click="$emit('open-account', alias)">{{ accountEmail }}</button>
          </span>
          <span class="inbox-alias-bar__meta-item" :title="lastSyncedFull">{{ t("inboxSec.viewer.lastSynced", { time: lastSyncedLabel }, `同步：${lastSyncedLabel}`) }}</span>
          <span v-if="totalArchived > 0" class="inbox-alias-bar__meta-item">{{ t("inboxSec.viewer.archivedCount", { count: formatNum(totalArchived) }, `归档 ${totalArchived} 封`) }}</span>
        </div>
      </div>

      <div class="inbox-alias-bar__actions">
        <el-button type="primary" :icon="Refresh" :loading="syncing" :disabled="loading" @click="$emit('sync')">{{ t("inboxSec.viewer.syncLatestBtn", {}, "同步新信") }}</el-button>
        <el-button v-if="canCopyShare" :icon="Link" @click="$emit('copy-share', alias)">{{ t("inboxSec.viewer.copyShareBtn", {}, "分享链接") }}</el-button>
        <el-button v-if="canCopyOtp" :icon="Key" @click="$emit('copy-otp-link', alias)">{{ t("inboxSec.viewer.copyOtpLinkBtn", {}, "OTP 链接") }}</el-button>
        <el-button v-if="compact" :icon="FullScreen" @click="$emit('open-full-page', alias)">{{ t("inboxSec.viewer.openFullPageBtn", {}, "独立页打开") }}</el-button>
      </div>
    </header>

    <el-alert
      v-if="effectiveSyncWarning"
      class="inbox-warning-strip"
      :type="syncWarningAlertType"
      :title="effectiveSyncWarning"
      show-icon
      :closable="false"
      :role="syncWarningRole"
    />

    <div v-if="activeTag" class="inbox-filter-strip" role="status" aria-live="polite">
      <span class="inbox-filter-strip__label">{{ t("inboxSec.viewer.tagFilterLabel", {}, "子地址筛选：") }}<span class="inbox-tag-pill">+{{ activeTag }}</span></span>
      <el-button size="small" text type="primary" :icon="Close" @click="$emit('clear-tag')">{{ t("inboxSec.viewer.clearTagBtn", {}, "查看全部") }}</el-button>
    </div>

    <div class="inbox-workspace" :class="{ 'inbox-workspace--compact': compact }">
      <aside class="inbox-list-pane lg-crystal-panel lg-conic-rim" :aria-label="t('inboxSec.viewer.listAria', { title: resolvedPaneTitle }, `${resolvedPaneTitle}列表`)">
        <div class="inbox-pane-header">
          <strong>{{ resolvedPaneTitle }}</strong>
          <span class="inbox-pane-header__count">{{ (initializing || loading) && messages.length === 0 ? tt("加载中…", "Loading…") : t("inboxSec.viewer.paneCount", { count: formatNum(messages.length) }, `${messages.length} 封`) }}</span>
        </div>

        <div v-if="(loading || initializing) && messages.length === 0" class="inbox-list-skeleton" aria-busy="true">
          <el-skeleton :rows="6" animated />
        </div>

        <div v-else-if="messages.length === 0" class="inbox-list-empty">
          <EmptyState
            class="empty-state--compact"
            level="h3"
            :title="activeTag ? t('inboxSec.viewer.emptyTagTitle', { tag: activeTag }, `未找到 +${activeTag} 的邮件`) : t('inboxSec.viewer.emptyTitle', {}, '暂无归档邮件')"
            :description="activeTag ? t('inboxSec.viewer.emptyTagDesc', {}, '可清除子地址筛选查看全部，或点击同步新信。') : t('inboxSec.viewer.emptyDesc', {}, '点击右上角「同步新信」拉取最近邮件。')"
          >
            <div class="button-row">
              <el-button v-if="activeTag" size="small" @click="$emit('clear-tag')">{{ t("inboxSec.viewer.viewAllMailBtn", {}, "全部邮件") }}</el-button>
              <el-button type="primary" size="small" :icon="Refresh" :loading="syncing" @click="$emit('sync')">{{ t("inboxSec.viewer.syncLatestBtn", {}, "同步新信") }}</el-button>
            </div>
          </EmptyState>
        </div>

        <ul v-else class="inbox-message-list" role="listbox" :aria-label="resolvedPaneTitle">
          <li v-for="msg in messages" :key="messageKey(msg)">
            <div class="inbox-message-card lg-crystal-subrow" :class="{ 'is-selected': selectedMessage && messageKey(selectedMessage) === messageKey(msg) }" role="option" tabindex="0" :aria-selected="Boolean(selectedMessage && messageKey(selectedMessage) === messageKey(msg))" @click="selectMessage(msg)" @keydown.enter.prevent="selectMessage(msg)" @keydown.space.prevent="selectMessage(msg)">
              <div class="inbox-message-card__top">
                <div class="inbox-message-card__sender">
                  <strong class="inbox-message-card__sender-name" :title="senderDisplay(msg).primary">{{ senderDisplay(msg).primary }}</strong>
                  <small v-if="senderDisplay(msg).secondary" class="inbox-message-card__sender-email" :title="senderDisplay(msg).secondary">{{ senderDisplay(msg).secondary }}</small>
                </div>
                <time class="inbox-message-card__time" :datetime="msg.received_at || undefined" :title="formatTime(msg.received_at, { seconds: true })">{{ formatRelativeMailTime(msg.received_at) }}</time>
              </div>
              <div class="inbox-message-card__subject" :title="msg.subject || undefined">{{ msg.subject || t("inboxSec.viewer.noSubject", {}, "（无主题）") }}</div>
              <p v-if="msg.snippet" class="inbox-message-card__snippet" :title="msg.snippet">{{ msg.snippet }}</p>
              <div class="inbox-message-card__badges">
                <button
                  v-if="msg.otp"
                  type="button"
                  class="inbox-otp-pill"
                  :class="{ 'is-stale': isMessageOtpStale(msg) }"
                  :title="isMessageOtpStale(msg) ? t('inboxSec.viewer.staleOtpTip', {}, '历史验证码（已过常规有效期）') : t('inboxSec.viewer.copyOtpTip', { otp: msg.otp }, `复制验证码 ${msg.otp}`)"
                  :aria-label="t('inboxSec.viewer.copyOtpTip', { otp: msg.otp }, `复制验证码 ${msg.otp}`)"
                  @click.stop="copyOtp(msg.otp)"
                >
                  <el-icon aria-hidden="true"><Key /></el-icon><span>{{ msg.otp }}</span><el-icon class="inbox-otp-pill__copy" aria-hidden="true"><CopyDocument /></el-icon>
                </button>
                <span v-for="tag in msg.plus_tags || []" :key="tag" class="inbox-tag-pill">+{{ tag }}</span>
                <span
                  v-if="msg.attachments && msg.attachments.length"
                  class="inbox-attachment-pill lg-crystal-subrow"
                  :title="t('inboxSec.viewer.attachmentCountTip', { count: formatNum(msg.attachments.length) }, `${msg.attachments.length} 个附件`)"
                >
                  <el-icon aria-hidden="true"><Paperclip /></el-icon>
                  <span>{{ formatNum(msg.attachments.length) }}</span>
                </span>
              </div>
            </div>
          </li>
        </ul>
      </aside>

      <section ref="detailPaneRef" class="inbox-detail-pane lg-crystal-panel lg-conic-rim" :aria-label="t('inboxSec.viewer.detailAria', {}, '邮件正文详情')" :aria-busy="loading || initializing">
        <div v-if="(loading || initializing) && !selectedMessage" class="inbox-detail-skeleton">
          <el-skeleton :rows="10" animated />
        </div>

        <EmptyState
          v-else-if="!selectedMessage"
          level="h3"
          :title="t('inboxSec.viewer.selectPromptTitle', {}, '选择一封邮件查看详情')"
          :description="t('inboxSec.viewer.selectPromptDesc', {}, '点击左侧邮件即可安全预览正文、信头与验证码。')"
        />

        <article v-else class="inbox-detail-article">
          <div
            v-if="selectedMessage.otp"
            class="inbox-otp-banner"
            :class="{ 'is-stale': isSelectedOtpStale }"
            role="region"
            :aria-label="t('inboxSec.viewer.otpRegionAria', {}, '识别到的验证码')"
          >
            <div class="inbox-otp-banner__copy">
              <span class="inbox-otp-banner__label">{{ isSelectedOtpStale ? t("inboxSec.viewer.staleOtpLabel", {}, "历史验证码") : t("inboxSec.viewer.otpBannerLabel", {}, "验证码") }}</span>
              <code class="inbox-otp-banner__code lg-crystal-subrow">{{ selectedMessage.otp }}</code>
              <el-tag v-if="isSelectedOtpStale" size="small" type="warning" effect="plain">
                {{ t("inboxSec.viewer.staleOtpBadge", { time: formatRelativeMailTime(selectedMessage.received_at) }, `已过时效（${formatRelativeMailTime(selectedMessage.received_at)}）`) }}
              </el-tag>
            </div>
            <el-button :type="isSelectedOtpStale ? 'default' : 'primary'" size="small" :icon="CopyDocument" @click="copyOtp(selectedMessage.otp)">
              {{ isSelectedOtpStale ? t("inboxSec.viewer.copyStaleOtpBtn", {}, "复制历史码") : t("inboxSec.viewer.copyOtpBtn", {}, "复制验证码") }}
            </el-button>
          </div>

          <header class="inbox-detail-header">
            <div class="inbox-detail-header__title-row">
              <h3 class="inbox-detail-header__subject">{{ selectedMessage.subject || t("inboxSec.viewer.noSubject", {}, "（无主题）") }}</h3>
              <el-button size="small" text :aria-expanded="headersExpanded" @click="headersExpanded = !headersExpanded">
                {{ headersExpanded ? t("inboxSec.viewer.collapseHeaders", {}, "收起信头") : t("inboxSec.viewer.expandHeaders", {}, "展开信头") }}
                <el-icon class="el-icon--right" aria-hidden="true">
                  <ArrowUp v-if="headersExpanded" />
                  <ArrowDown v-else />
                </el-icon>
              </el-button>
            </div>

            <div class="inbox-detail-header__summary">
              <span>{{ t("inboxSec.viewer.fromPrefix", {}, "发件人：") }}<strong>{{ formatPartyDisplay(selectedMessage.from) || t("inboxSec.viewer.unknownSender", {}, "未知发件人") }}</strong></span>
              <time :datetime="selectedMessage.received_at || undefined" :title="formatTime(selectedMessage.received_at, { seconds: true })">
                {{ formatTime(selectedMessage.received_at, { seconds: true }) }}
              </time>
            </div>

            <dl v-if="headersExpanded" class="inbox-headers-grid lg-crystal-subrow">
              <div><dt>{{ t("inboxSec.viewer.fromLabel", {}, "发件人") }}</dt><dd>{{ formatPartyDisplay(selectedMessage.from) || "-" }}</dd></div>
              <div>
                <dt>{{ t("inboxSec.viewer.toLabel", {}, "收件地址") }}</dt>
                <dd>
                  <template v-if="recipientEntries.length">
                    <span v-for="(entry, idx) in recipientEntries" :key="`${entry.raw}-${idx}`" class="inbox-recipient-item">
                      <template v-if="entry.name">{{ entry.name }} &lt;</template>
                      <template v-if="entry.tag"><span>{{ entry.localBase }}</span><mark class="inbox-recipient-tag">+{{ entry.tag }}</mark><span>@{{ entry.domain }}</span></template>
                      <template v-else>{{ entry.email || entry.raw }}</template>
                      <template v-if="entry.name">&gt;</template>
                      <template v-if="idx < recipientEntries.length - 1">{{ t("inboxSec.viewer.listSep", {}, "，") }}</template>
                    </span>
                  </template>
                  <template v-else>-</template>
                </dd>
              </div>
              <div v-if="ccEntries.length">
                <dt>{{ t("inboxSec.viewer.ccLabel", {}, "抄送") }}</dt>
                <dd>
                  <span v-for="(entry, idx) in ccEntries" :key="`${entry.raw}-${idx}`" class="inbox-recipient-item">
                    <template v-if="entry.name">{{ entry.name }} &lt;</template>
                    <template v-if="entry.tag"><span>{{ entry.localBase }}</span><mark class="inbox-recipient-tag">+{{ entry.tag }}</mark><span>@{{ entry.domain }}</span></template>
                    <template v-else>{{ entry.email || entry.raw }}</template>
                    <template v-if="entry.name">&gt;</template>
                    <template v-if="idx < ccEntries.length - 1">{{ t("inboxSec.viewer.listSep", {}, "，") }}</template>
                  </span>
                </dd>
              </div>
              <div><dt>{{ t("inboxSec.viewer.receivedAtLabel", {}, "收件时间") }}</dt><dd>{{ formatTime(selectedMessage.received_at, { seconds: true }) }}</dd></div>
              <div><dt>{{ t("inboxSec.viewer.sentAtLabel", {}, "发件时间") }}</dt><dd>{{ formatTime(selectedMessage.sent_at, { seconds: true }) }}</dd></div>
              <div>
                <dt>{{ t("inboxSec.viewer.sizeLabel", {}, "大小") }}</dt>
                <dd>
                  {{ formatByteSize(selectedMessage.content_bytes) }}
                  <el-tag v-if="selectedMessage.body_truncated" size="small" type="warning" effect="plain">{{ t("inboxSec.viewer.bodyTruncated", {}, "已截断") }}</el-tag>
                </dd>
              </div>
              <div v-if="selectedMessage.attachments && selectedMessage.attachments.length" class="inbox-headers-grid__full">
                <dt>{{ t("inboxSec.viewer.attachmentsLabel", { count: formatNum(selectedMessage.attachments.length) }, `附件（${selectedMessage.attachments.length}）`) }}</dt>
                <dd class="inbox-attachment-list">
                  <el-tag v-for="(att, idx) in selectedMessage.attachments" :key="`${att.filename || 'att'}-${idx}`" size="small" effect="plain" type="info">
                    <el-icon aria-hidden="true"><Paperclip /></el-icon>
                    {{ att.filename || t("inboxSec.viewer.unnamedAttachment", {}, "未命名附件") }}
                    <template v-if="att.size !== undefined && att.size !== null"> ({{ formatByteSize(att.size) }})</template>
                  </el-tag>
                </dd>
              </div>
            </dl>
          </header>

          <div class="inbox-view-toolbar">
            <div ref="viewModeTrackRef" class="inbox-segmented lg-segmented" role="tablist" :aria-label="t('inboxSec.viewer.viewTabsAria', {}, '邮件内容视图')">
              <span class="lg-segmented__thumb" :style="viewModeThumbStyle" aria-hidden="true" />
              <button
                type="button"
                role="tab"
                class="inbox-segmented__btn lg-segmented__btn"
                :class="{ 'is-active': viewMode === 'html' }"
                :aria-selected="viewMode === 'html'"
                :data-seg-active="viewMode === 'html' ? 'true' : 'false'"
                :disabled="!hasRenderableHtml"
                @click="viewMode = 'html'"
              >
                {{ t("inboxSec.viewer.viewHtml", {}, "富文本") }}
              </button>
              <button
                type="button"
                role="tab"
                class="inbox-segmented__btn lg-segmented__btn"
                :class="{ 'is-active': viewMode === 'text' }"
                :aria-selected="viewMode === 'text'"
                :data-seg-active="viewMode === 'text' ? 'true' : 'false'"
                @click="viewMode = 'text'"
              >
                {{ t("inboxSec.viewer.viewText", {}, "纯文本") }}
              </button>
              <button
                type="button"
                role="tab"
                class="inbox-segmented__btn lg-segmented__btn"
                :class="{ 'is-active': viewMode === 'meta' }"
                :aria-selected="viewMode === 'meta'"
                :data-seg-active="viewMode === 'meta' ? 'true' : 'false'"
                @click="viewMode = 'meta'"
              >
                {{ t("inboxSec.viewer.viewMeta", {}, "元数据") }}
              </button>
            </div>

            <div class="inbox-view-toolbar__extra">
              <button
                v-if="isDark && viewMode === 'html' && selectedMessage.safe_html"
                type="button"
                class="inbox-paper-toggle lg-crystal-subrow"
                :class="{ 'is-inverted': htmlSurfaceMode === 'invert' }"
                :aria-pressed="htmlSurfaceMode === 'invert'"
                data-testid="toggle-mail-surface"
                @click="toggleHtmlSurfaceMode"
              >
                {{ htmlSurfaceMode === "invert" ? t("inboxSec.viewer.lightPaperBtn", {}, "原色纸面") : t("inboxSec.viewer.darkInvertBtn", {}, "深色反相") }}
              </button>
              <el-button
                v-if="selectedMessage.remote_images_blocked || remoteImages"
                size="small"
                :type="remoteImages ? 'primary' : 'default'"
                plain
                :icon="Picture"
                :loading="loading"
                @click="$emit('toggle-remote-images')"
              >
                {{ remoteImages ? t("inboxSec.viewer.blockImagesBtn", {}, "屏蔽远程图片") : t("inboxSec.viewer.loadImagesBtn", {}, "加载远程图片") }}
              </el-button>
            </div>
          </div>

          <div v-if="showUnavailableNotice" class="inbox-content-notice" role="status">
            <el-icon aria-hidden="true"><Warning /></el-icon>
            <div>
              <strong>{{ contentStateLabel(selectedMessage.content_state) }}</strong>
              <p v-if="selectedMessage.snippet">{{ t("inboxSec.viewer.snippetPrefix", { snippet: selectedMessage.snippet }, `摘要：${selectedMessage.snippet}`) }}</p>
              <p v-else>{{ t("inboxSec.viewer.bodyUnavailableDesc", {}, "正文暂不可用，主题、发件人与验证码仍已保留。") }}</p>
            </div>
          </div>

          <div
            v-if="viewMode === 'html'"
            class="inbox-body-surface inbox-body-surface--html"
            :class="{
              'is-dark-host': isDark && Boolean(selectedMessage.safe_html),
              'is-surface-invert': isDark && htmlSurfaceMode === 'invert',
            }"
            :data-mail-surface="activeMailPalette.id"
          >
            <div v-if="hasRenderableHtml" class="mail-paper-stage">
              <iframe
                :key="mailFrameKey"
                ref="mailFrameRef"
                sandbox=""
                referrerpolicy="no-referrer"
                class="mail-sandbox-frame"
                :style="mailFrameInlineStyle"
                :srcdoc="sandboxedSrcdoc"
                :title="t('inboxSec.viewer.iframeTitle', {}, '邮件正文安全预览')"
                @load="handleMailFrameLoad"
              />
            </div>
            <div v-else-if="!showUnavailableNotice" class="inbox-body-empty">
              {{ t("inboxSec.viewer.noHtmlBody", {}, "无富文本正文，请切换至纯文本。") }}
            </div>
          </div>

          <div v-else-if="viewMode === 'text'" class="inbox-body-surface">
            <pre v-if="selectedMessage.text_body || selectedMessage.snippet" class="mail-plain-body">{{ selectedMessage.text_body || selectedMessage.snippet }}</pre>
            <div v-else-if="!showUnavailableNotice" class="inbox-body-empty">{{ t("inboxSec.viewer.noTextBody", {}, "无纯文本正文。") }}</div>
          </div>

          <div v-else class="inbox-meta-panel">
            <dl class="detail-grid">
              <div><dt>{{ t("inboxSec.viewer.metaArchiveId", {}, "归档 ID") }}</dt><dd>{{ selectedMessage.id ?? "-" }}</dd></div>
              <div><dt>{{ t("inboxSec.viewer.metaUid", {}, "邮箱 UID") }}</dt><dd>{{ selectedMessage.mailbox_uid ?? "-" }}</dd></div>
              <div><dt>{{ t("inboxSec.viewer.metaMessageId", {}, "Message-ID") }}</dt><dd><code>{{ selectedMessage.message_id || "-" }}</code></dd></div>
              <div><dt>{{ t("inboxSec.viewer.metaContentState", {}, "归档状态") }}</dt><dd>{{ contentStateLabel(selectedMessage.content_state) }}</dd></div>
              <div><dt>{{ t("inboxSec.viewer.metaBodySize", {}, "正文大小") }}</dt><dd>{{ formatByteSize(selectedMessage.content_bytes) }}</dd></div>
              <div>
                <dt>{{ t("inboxSec.viewer.metaFlags", {}, "内容标记") }}</dt>
                <dd>
                  {{ selectedMessage.has_html ? t("inboxSec.viewer.flagHasHtml", {}, "含 HTML") : t("inboxSec.viewer.flagPlainOnly", {}, "纯文本") }}
                  <template v-if="selectedMessage.body_truncated"> · {{ t("inboxSec.viewer.bodyTruncated", {}, "已截断") }}</template>
                  <template v-if="selectedMessage.remote_images_blocked"> · {{ t("inboxSec.viewer.flagImagesBlocked", {}, "远程图已拦截") }}</template>
                </dd>
              </div>
              <div v-if="selectedMessage.plus_tags && selectedMessage.plus_tags.length">
                <dt>{{ t("inboxSec.viewer.metaPlusTags", {}, "子地址标签") }}</dt>
                <dd>{{ selectedMessage.plus_tags.map((tag) => `+${tag}`).join(", ") }}</dd>
              </div>
            </dl>
          </div>
        </article>
      </section>
    </div>
  </div>
</template>

<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { ArrowDown, ArrowUp, Close, CopyDocument, FullScreen, Key, Link, Paperclip, Picture, Refresh, Warning } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import EmptyState from "./EmptyState.vue";
import { useLiquidSegmented } from "../composables/useLiquidMotion.js";
import * as i18nMod from "../i18n/index.js";
import { copyText } from "../utils/clipboard.js";
import * as fmtMod from "../utils/format.js";
import { formatTime } from "../utils/format.js";
import { buildSandboxedEmailSrcdoc, contentStateLabel, decodeAtEncodedAddress, formatByteSize, formatMailParty, formatRelativeMailTime, parsePlusTagAddress } from "../utils/inbox.js";
import { MAIL_HTML_SURFACE_MODES, buildRecipientEntries, enhanceRichMailSrcdoc, formatSenderSummary, resolveMailHtmlSurfacePalette, resolveMessageStableKey } from "../utils/mailHtmlTheme.js";

const i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (i18n ? i18n.t(key, params, fallback) : fallback || key);
const tt = (zh, en) => (i18n && typeof i18n.tt === "function" ? i18n.tt(zh, en) : zh);
const formatNum = (val) => (typeof fmtMod !== "undefined" && typeof fmtMod.formatNumber === "function" ? fmtMod.formatNumber(val) : String(val ?? 0));
const safeDecodeAddr = (raw) => (typeof decodeAtEncodedAddress === "function" ? decodeAtEncodedAddress(raw) : String(raw ?? ""));

const props = defineProps({
  alias: { type: Object, default: null },
  messages: { type: Array, default: () => [] },
  totalArchived: { type: Number, default: 0 },
  paneTitle: { type: String, default: "" },
  syncWarning: { type: String, default: "" },
  loading: { type: Boolean, default: false },
  initializing: { type: Boolean, default: false },
  syncing: { type: Boolean, default: false },
  activeTag: { type: String, default: "" },
  remoteImages: { type: Boolean, default: false },
  compact: { type: Boolean, default: false },
});

defineEmits(["sync", "clear-tag", "toggle-remote-images", "copy-share", "copy-otp-link", "open-full-page", "open-account"]);

const resolvedPaneTitle = computed(() => props.paneTitle || t("inboxSec.titles.latestMail", {}, "最新邮件"));

const effectiveSyncWarning = computed(() => {
  const direct = String(props.syncWarning || "").trim();
  if (direct) return direct;
  const code = String(props.alias?.storage_warning_code || props.alias?.storageWarningCode || "").trim();
  if (code === "ICLOUD_STORAGE_FULL") {
    return tt(
      "[ICLOUD_STORAGE_FULL] 所属 iCloud 存储空间已满，Apple 会拒收新入站邮件，请清理空间或扩容后让发件方重发。",
      "[ICLOUD_STORAGE_FULL] iCloud storage is full and Apple will reject incoming emails. Free space or upgrade storage, then resend.",
    );
  }
  return "";
});

const syncWarningAlertType = computed(() => {
  const msg = effectiveSyncWarning.value;
  if (!msg) return "info";
  if (msg.includes("ICLOUD_STORAGE_FULL")) return "error";
  if (/已停用|已过期|认证失败|隔离|受限|未开通|超时|expired|disabled|failed|restricted|timed out/i.test(msg)) {
    return "warning";
  }
  return "info";
});

const syncWarningRole = computed(() => (syncWarningAlertType.value === "error" ? "alert" : "status"));

const selectedMessageKey = ref("");
const viewMode = ref("html");
const viewModeTrackRef = ref(null);
const { thumbStyle: viewModeThumbStyle, syncThumb: syncViewModeThumb } = useLiquidSegmented(viewModeTrackRef, viewMode);
watch(selectedMessageKey, () => void nextTick(() => syncViewModeThumb({ animateDroplet: false })), { flush: "post" });
const headersExpanded = ref(false);
const detailPaneRef = ref(null);
const mailFrameRef = ref(null);
const mailFrameHeight = ref(0);
const isDark = ref(typeof document !== "undefined" && document.documentElement.classList.contains("dark"));
const htmlSurfaceMode = ref(isDark.value ? MAIL_HTML_SURFACE_MODES.INVERT : MAIL_HTML_SURFACE_MODES.PAPER);

watch(isDark, (dark) => {
  htmlSurfaceMode.value = dark ? MAIL_HTML_SURFACE_MODES.INVERT : MAIL_HTML_SURFACE_MODES.PAPER;
});

let themeObserver = null;

onMounted(() => {
  if (typeof document === "undefined" || typeof MutationObserver === "undefined") return;
  const syncTheme = () => {
    isDark.value = document.documentElement.classList.contains("dark");
  };
  syncTheme();
  themeObserver = new MutationObserver(syncTheme);
  themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ["class"] });
});

onBeforeUnmount(() => {
  themeObserver?.disconnect();
  themeObserver = null;
});

const messageKey = resolveMessageStableKey;

function senderDisplay(msg) {
  let normalized = msg;
  if (msg && Array.isArray(msg.from) && msg.from.length > 0) {
    const first = msg.from[0] || {};
    const nextEmail = safeDecodeAddr(first.email || "");
    const rawName = String(first.name || "").trim();
    const nextName = !rawName.includes("@") && /_at_/i.test(rawName) ? safeDecodeAddr(rawName) : rawName;
    if (nextEmail !== (first.email || "") || nextName !== rawName) {
      normalized = { ...msg, from: [{ ...first, email: nextEmail, name: nextName }, ...msg.from.slice(1)] };
    }
  } else if (msg && !Array.isArray(msg.from) && (msg.from || msg.from_addr)) {
    normalized = { ...msg, from: [{ email: safeDecodeAddr(msg.from || msg.from_addr) }] };
  }
  const res = typeof formatSenderSummary === "function" ? formatSenderSummary(normalized) : { primary: "", secondary: "" };
  const rawPrimary = safeDecodeAddr(res?.primary || "");
  const primary = !rawPrimary || rawPrimary === "未知发件人"
    ? t("inboxSec.viewer.unknownSender", {}, "未知发件人")
    : rawPrimary;
  const secondary = safeDecodeAddr(res?.secondary || "");
  return { primary, secondary: secondary === primary ? "" : secondary };
}

function formatPartyDisplay(party) {
  const formatted = typeof formatMailParty === "function" ? formatMailParty(party) : "";
  return safeDecodeAddr(formatted);
}

const selectedMessage = computed(() => {
  if (!props.messages.length) return null;
  return props.messages.find((item) => messageKey(item) === selectedMessageKey.value) || props.messages[0];
});

watch(
  () => props.messages,
  (list) => {
    if (!list.length) {
      selectedMessageKey.value = "";
      return;
    }
    if (!list.some((item) => messageKey(item) === selectedMessageKey.value)) {
      selectedMessageKey.value = messageKey(list[0]);
    }
  },
  { immediate: true },
);

const hasRenderableHtml = computed(() => Boolean(selectedMessage.value?.has_html && String(selectedMessage.value?.safe_html || "").trim()));
watch(
  selectedMessage,
  (msg, prev) => {
    if (!msg) { mailFrameHeight.value = 0; return; }
    const canHtml = Boolean(msg.has_html && String(msg.safe_html || "").trim());
    if (messageKey(msg) !== messageKey(prev)) {
      mailFrameHeight.value = 0;
      viewMode.value = canHtml ? "html" : "text";
    } else if (viewMode.value === "html" && !canHtml) {
      viewMode.value = "text";
    }
  },
  { immediate: true },
);

function selectMessage(msg) {
  selectedMessageKey.value = messageKey(msg);
  if (typeof window !== "undefined" && window.innerWidth < 900) {
    detailPaneRef.value?.scrollIntoView?.({ behavior: "smooth", block: "nearest" });
  }
}

function toggleHtmlSurfaceMode() {
  htmlSurfaceMode.value =
    htmlSurfaceMode.value === MAIL_HTML_SURFACE_MODES.INVERT
      ? MAIL_HTML_SURFACE_MODES.PAPER
      : MAIL_HTML_SURFACE_MODES.INVERT;
}

const aliasGroupName = computed(() => {
  const raw = String(props.alias?.group_name || props.alias?.groupName || "").trim();
  if (!raw) return "";
  return raw.toLowerCase() === "default" ? t("poolSec.defaultGroup", {}, "默认分组") : raw;
});
const accountEmail = computed(() => props.alias?.account_email || props.alias?.accountEmail || "");
const aliasEnabled = computed(() => props.alias?.enabled !== false);
const accountEnabled = computed(() => (props.alias?.account_enabled ?? props.alias?.accountEnabled) !== false);

const mailTransport = computed(() => {
  const raw = String(props.alias?.mail_transport || props.alias?.mailTransport || "imap").trim().toLowerCase();
  if (raw === "apple_native" || raw === "webmail" || raw === "none") return raw;
  return "imap";
});
const mailTransportLabel = computed(() => {
  if (mailTransport.value === "apple_native") return t("inboxSec.viewer.transportNative", {}, "原生邮件");
  if (mailTransport.value === "webmail") return t("inboxSec.viewer.transportWebmail", {}, "网页收件");
  if (mailTransport.value === "none") return t("inboxSec.viewer.transportLocal", {}, "本地归档");
  return t("inboxSec.viewer.transportImap", {}, "IMAP");
});
const mailTransportTagType = computed(() => {
  if (mailTransport.value === "apple_native") return "success";
  if (mailTransport.value === "webmail") return "primary";
  return "info";
});

const sharePath = computed(() => props.alias?.inbox_share_path || props.alias?.inboxSharePath || "");
const otpUrlPath = computed(() => props.alias?.otp_url_path || props.alias?.otpUrlPath || "");
const isAliasConfirmationPending = computed(
  () =>
    props.alias?.enabled === false &&
    String(props.alias?.last_sync_error || props.alias?.lastSyncError || "").trim() === "APPLE_ALIAS_CONFIRMATION_PENDING",
);
const canCopyShare = computed(() =>
  Boolean(
    sharePath.value ||
      (props.alias?.id && !isAliasConfirmationPending.value && (props.alias?.credential_mode || props.alias?.credentialMode) !== "legacy"),
  ),
);
const canCopyOtp = computed(() => Boolean(otpUrlPath.value || (props.alias?.id && !isAliasConfirmationPending.value)));
const lastSyncedRaw = computed(() => props.alias?.last_synced_at || props.alias?.lastSyncedAt || null);
const lastSyncedLabel = computed(() =>
  lastSyncedRaw.value ? formatRelativeMailTime(lastSyncedRaw.value) : t("inboxSec.viewer.neverSynced", {}, "未同步"),
);
const lastSyncedFull = computed(() =>
  lastSyncedRaw.value ? formatTime(lastSyncedRaw.value, { seconds: true }) : t("inboxSec.viewer.neverSynced", {}, "未同步"),
);

const OTP_FRESH_WINDOW_MS = 30 * 60 * 1000;
function isMessageOtpStale(msg) {
  const ts = msg?.received_at ? Date.parse(msg.received_at) : NaN;
  return Number.isFinite(ts) && Date.now() - ts > OTP_FRESH_WINDOW_MS;
}
const isSelectedOtpStale = computed(() => isMessageOtpStale(selectedMessage.value));

const recipientEntries = computed(() => buildRecipientEntries(selectedMessage.value?.to, parsePlusTagAddress));
const ccEntries = computed(() => buildRecipientEntries(selectedMessage.value?.cc, parsePlusTagAddress));

const activeMailPalette = computed(() =>
  resolveMailHtmlSurfacePalette({ dark: isDark.value, surfaceMode: htmlSurfaceMode.value }),
);

const sandboxedSrcdoc = computed(() =>
  enhanceRichMailSrcdoc(
    buildSandboxedEmailSrcdoc(selectedMessage.value?.safe_html || "", { dark: false, remoteImages: props.remoteImages }),
    { dark: isDark.value, surfaceMode: htmlSurfaceMode.value },
  ),
);
const mailFrameKey = computed(() => `${selectedMessageKey.value}:${activeMailPalette.value.id}:${props.remoteImages ? 1 : 0}`);
const mailFrameInlineStyle = computed(() => {
  const minH = props.compact ? 360 : 420;
  return mailFrameHeight.value > minH ? { height: `${Math.min(mailFrameHeight.value, 2400)}px` } : {};
});
function handleMailFrameLoad(event) {
  const frame = event?.target || mailFrameRef.value;
  try {
    const doc = frame?.contentDocument;
    const measured = Math.max(doc?.documentElement?.scrollHeight || 0, doc?.body?.scrollHeight || 0);
    if (Number.isFinite(measured) && measured > 0) mailFrameHeight.value = Math.ceil(measured) + 16;
  } catch { /* sandbox="" opaque origin: keep CSS min-height/height */ }
}

const showUnavailableNotice = computed(() => {
  const msg = selectedMessage.value;
  if (!msg) return false;
  const state = String(msg.content_state || "").toLowerCase();
  if (!state || state === "available") return false;
  if (viewMode.value === "html") return !msg.safe_html;
  if (viewMode.value === "text") return !msg.text_body;
  return false;
});

async function copyAddress() {
  const address = props.alias?.address;
  if (!address) return;
  if (await copyText(address)) ElMessage.success(t("inboxSec.viewer.addressCopied", {}, "已复制邮箱地址"));
  else ElMessage.error(t("inboxSec.viewer.copyFailed", {}, "复制失败，请手动复制"));
}

async function copyOtp(otp) {
  if (!otp) return;
  if (await copyText(String(otp))) ElMessage.success(t("inboxSec.viewer.otpCopied", { otp }, `已复制验证码 ${otp}`));
  else ElMessage.error(t("inboxSec.viewer.copyFailed", {}, "复制失败，请手动复制"));
}
</script>

<style scoped>
.inbox-viewer { display: flex; flex-direction: column; gap: 14px; min-width: 0; }
.inbox-alias-bar {
  display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap;
  gap: 14px 20px; padding: 16px 18px; border-radius: 16px;
}
.inbox-viewer--compact .inbox-alias-bar { padding: 12px 14px; border-radius: 14px; }
.inbox-alias-bar__identity { display: flex; flex-direction: column; gap: 6px; min-width: 0; flex: 1 1 300px; }
.inbox-alias-bar__address-row { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.inbox-alias-bar__address { font-size: 16px; font-weight: 700; color: var(--text); overflow-wrap: anywhere; }
.inbox-alias-bar__meta { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 16px; color: var(--text-secondary); font-size: 12px; }
.inbox-inline-link { padding: 0; border: 0; background: transparent; color: var(--primary); font-weight: 600; cursor: pointer; }
.inbox-inline-link:hover { text-decoration: underline; }
.inbox-alias-bar__actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.inbox-warning-strip { border-radius: 12px; }
.inbox-filter-strip {
  display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 10px;
  padding: 9px 14px; background: var(--purple-soft); border-radius: 12px; font-size: 13px; color: var(--text);
  border: 1px solid color-mix(in srgb, var(--purple) 26%, var(--border));
}
.inbox-filter-strip__label { display: inline-flex; align-items: center; gap: 8px; }

.inbox-workspace { display: grid; grid-template-columns: 320px minmax(0, 1fr); gap: 16px; align-items: stretch; min-height: 360px; }
.inbox-workspace--compact { min-height: 320px; }
.inbox-list-pane, .inbox-detail-pane {
  position: relative; isolation: isolate; border-radius: 16px; min-width: 0; min-height: 0; display: flex; flex-direction: column; overflow: hidden;
}
.inbox-pane-header {
  display: flex; align-items: center; justify-content: space-between; padding: 12px 14px;
  border-bottom: 1px solid var(--border); background: transparent; font-size: 13px;
}
.inbox-pane-header__count { color: var(--text-muted); font-size: 12px; }
.inbox-list-skeleton, .inbox-list-empty, .inbox-detail-skeleton { padding: 16px; }

.inbox-message-list { list-style: none; margin: 0; padding: 8px 8px 14px; scroll-padding-bottom: 14px; display: flex; flex-direction: column; gap: 6px; overflow-y: auto; max-height: 640px; flex: 1 1 auto; }
.inbox-message-card {
  display: flex; flex-direction: column; gap: 6px; padding: 12px; border-radius: 12px; cursor: pointer;
  transition: background-color 140ms ease, border-color 140ms ease, box-shadow 140ms ease;
}
.inbox-message-card:hover {
  background: var(--lg-table-row-hover-bg, var(--row-hover));
  border-color: var(--lg-edge-2, var(--border-strong));
}
.inbox-message-card.is-selected {
  background: var(--primary-soft); border-color: color-mix(in srgb, var(--primary) 42%, var(--border)); box-shadow: var(--control-shadow);
}
.inbox-message-card__top { display: flex; align-items: flex-start; justify-content: space-between; gap: 8px; }
.inbox-message-card__sender { display: flex; flex-direction: column; min-width: 0; }
.inbox-message-card__sender-name { font-size: 13px; font-weight: 650; color: var(--text); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.inbox-message-card__sender-email { font-size: 11px; color: var(--text-muted); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.inbox-message-card__time { flex: 0 0 auto; color: var(--text-muted); font-size: 11px; white-space: nowrap; }
.inbox-message-card__subject {
  font-size: 13px; font-weight: 600; color: var(--text); line-height: 1.4;
  display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden;
}
.inbox-message-card__snippet {
  font-size: 12px; color: var(--text-secondary); line-height: 1.45; word-break: break-word;
  display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden;
}
.inbox-message-card__badges { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; margin-top: 2px; }
.inbox-otp-pill {
  display: inline-flex; align-items: center; gap: 5px; padding: 3px 9px; border-radius: 999px;
  border: 1px solid color-mix(in srgb, var(--success) 35%, var(--border)); background: var(--success-soft);
  color: var(--success); font-family: "SFMono-Regular", Consolas, "Liberation Mono", monospace;
  font-size: 12px; font-weight: 700; cursor: pointer;
}
.inbox-otp-pill:hover { filter: brightness(0.96); }
.inbox-otp-pill.is-stale {
  border-color: color-mix(in srgb, var(--warning) 36%, var(--border));
  background: var(--warning-soft); color: var(--warning);
}
.inbox-otp-pill__copy { opacity: 0.85; }
.inbox-tag-pill { display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 999px; background: var(--purple-soft); color: var(--purple); font-size: 11px; font-weight: 600; }
.inbox-attachment-pill { display: inline-flex; align-items: center; gap: 3px; padding: 2px 7px; border-radius: 999px; color: var(--text-secondary); font-size: 11px; }

.inbox-detail-article { position: relative; z-index: 4; display: flex; flex-direction: column; flex: 1 1 auto; min-height: 0; }
.inbox-otp-banner {
  display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 12px;
  margin: 14px 18px 0; padding: 12px 16px; background: var(--success-soft);
  border: 1px solid color-mix(in srgb, var(--success) 30%, var(--border)); border-radius: 12px;
}
.inbox-otp-banner__copy { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; }
.inbox-otp-banner__label { color: var(--success); font-size: 13px; font-weight: 600; }
.inbox-otp-banner.is-stale {
  background: var(--warning-soft);
  border-color: color-mix(in srgb, var(--warning) 35%, var(--border));
}
.inbox-otp-banner.is-stale .inbox-otp-banner__label { color: var(--warning); }
.inbox-otp-banner__code {
  padding: 3px 10px; border-radius: 8px; color: var(--text);
  border: 1px solid color-mix(in srgb, var(--success) 25%, var(--border));
  font-size: 18px; font-weight: 750; letter-spacing: 0.08em;
}
.inbox-detail-header { padding: 16px 18px 14px; border-bottom: 1px solid var(--border); display: flex; flex-direction: column; gap: 10px; }
.inbox-detail-header__title-row { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; }
.inbox-detail-header__subject { font-size: 18px; font-weight: 700; line-height: 1.4; color: var(--text); overflow-wrap: anywhere; }
.inbox-detail-header__summary { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 16px; color: var(--text-secondary); font-size: 13px; }
.inbox-headers-grid {
  display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px 18px;
  padding: 12px 14px; border-radius: 10px; font-size: 12px;
}
.inbox-headers-grid__full { grid-column: 1 / -1; }
.inbox-headers-grid dt { color: var(--text-muted); margin-bottom: 3px; }
.inbox-headers-grid dd { color: var(--text); overflow-wrap: anywhere; }
.inbox-recipient-tag { padding: 0 4px; border-radius: 4px; background: var(--purple-soft); color: var(--purple); font-weight: 650; }
.inbox-attachment-list { display: flex; flex-wrap: wrap; gap: 6px; }

.inbox-view-toolbar {
  display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap;
  gap: 10px; padding: 10px 18px; border-bottom: 1px solid var(--border); background: transparent;
}
.inbox-view-toolbar__extra { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.inbox-segmented { display: inline-flex; padding: 3px; gap: 2px; }
.inbox-segmented__btn {
  padding: 5px 12px; border: 0; background: transparent;
  color: var(--text-secondary); font-size: 12px; font-weight: 560; cursor: pointer;
  transition: color 140ms ease;
}
.inbox-segmented__btn:hover:not(:disabled) { color: var(--text); }
.inbox-segmented__btn.is-active { color: var(--primary); background: transparent; font-weight: 650; }
.inbox-segmented__btn:disabled { opacity: 0.45; cursor: not-allowed; }
.inbox-paper-toggle {
  padding: 4px 11px; border-radius: 999px;
  color: var(--text-secondary); font-size: 12px; font-weight: 600; cursor: pointer;
  transition: background-color 120ms ease, border-color 120ms ease, color 120ms ease;
}
.inbox-paper-toggle:hover { color: var(--text); border-color: var(--primary); }
.inbox-paper-toggle.is-inverted { background: var(--primary-soft); border-color: var(--primary); color: var(--primary); }

.inbox-content-notice {
  display: flex; align-items: flex-start; gap: 10px; margin: 14px 18px 0; padding: 12px 14px;
  border-radius: 10px; background: var(--warning-soft); color: var(--warning); font-size: 13px; line-height: 1.5;
}
.inbox-content-notice .el-icon { margin-top: 2px; flex: 0 0 auto; }
.inbox-content-notice p { margin-top: 4px; color: var(--text-secondary); font-size: 12px; }

.inbox-body-surface { position: relative; z-index: 4; isolation: isolate; flex: 1 1 auto; display: flex; flex-direction: column; width: 100%; min-height: 280px; }
.mail-paper-stage { position: relative; z-index: 4; isolation: isolate; flex: 1 1 auto; display: flex; flex-direction: column; width: 100%; min-height: 280px; background: var(--lg-text-carrier-sub-bg, transparent); color: var(--text); border-radius: 12px; overflow: hidden; }
.inbox-body-surface--html.is-dark-host {
  padding: 12px 14px 14px;
  background: transparent;
}
.inbox-body-surface--html.is-dark-host .mail-paper-stage {
  border-radius: 12px; overflow: hidden; background: var(--lg-text-carrier-sub-bg, transparent);
  border: 1px solid rgba(148, 184, 255, 0.28);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.24), 0 8px 24px rgba(2, 6, 15, 0.34);
}
.inbox-body-surface--html.is-dark-host.is-surface-invert .mail-paper-stage {
  background: rgba(18, 20, 23, 0.72); border-color: rgba(148, 184, 255, 0.22);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.08), 0 8px 24px rgba(2, 6, 15, 0.42);
}
.mail-sandbox-frame { position: relative; z-index: 4; width: 100%; height: 100%; flex: 1 1 auto; min-height: 280px; border: 0; background: #ffffff; display: block; }
.inbox-body-surface--html.is-dark-host .mail-sandbox-frame { background: #f8fafc; }
.inbox-body-surface--html.is-dark-host.is-surface-invert .mail-sandbox-frame { background: #121417; }
.inbox-workspace--compact .mail-sandbox-frame { min-height: 280px; height: max(300px, 42vh); }

.mail-plain-body {
  position: relative; z-index: 4; min-height: 180px; margin: 0; padding: 18px 20px; white-space: pre-wrap; word-break: break-word;
  font-family: "SFMono-Regular", Consolas, "Liberation Mono", monospace;
  font-size: 13px; line-height: 1.65; background: var(--lg-text-carrier-sub-bg, transparent); color: var(--text); overflow: auto;
}
.inbox-body-empty { position: relative; z-index: 4; padding: 36px 20px; text-align: center; color: var(--text-muted); font-size: 13px; }
.inbox-meta-panel { position: relative; z-index: 4; padding: 18px; }

@media (max-width: 900px) {
  .inbox-workspace { grid-template-columns: minmax(0, 1fr); min-height: 0; }
  .inbox-message-list { max-height: 320px; }
  .inbox-headers-grid { grid-template-columns: minmax(0, 1fr); }
}
</style>
