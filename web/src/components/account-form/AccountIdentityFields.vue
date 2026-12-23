<template>
  <el-form-item :label="t('accountsSec.form.nameLabel', {}, '备注')" prop="name">
    <el-input
      v-model="form.name"
      maxlength="80"
      show-word-limit
      :placeholder="t('accountsSec.form.namePlaceholder', {}, '例如：美区主号-01')"
      autocomplete="off"
    />
  </el-form-item>

  <el-form-item v-if="!isCustomMailbox" data-label="iCloud 主号邮箱" :label="tt('iCloud 主号邮箱', 'Primary iCloud Email')" prop="email">
    <el-input
      v-model="form.email"
      type="email"
      placeholder="name@icloud.com"
      autocomplete="email"
      :readonly="emailLocked"
    />
    <p v-if="emailLocked" class="field-help">
      {{ t("accountsSec.form.emailLockedHint", {}, "已有隐私邮箱后，主号邮箱不能修改。") }}
    </p>
  </el-form-item>

  <el-form-item v-if="isCustomMailbox" data-label="邮箱后缀" :label="tt('邮箱后缀', 'Email Domain Suffix')" prop="emailSuffix">
    <el-input
      v-model="form.emailSuffix"
      :placeholder="tt('example.com 或 @example.com', 'example.com or @example.com')"
      autocomplete="off"
      :readonly="emailLocked"
    />
    <p class="field-help">
      {{ tt("按 8–12 位字母数字 + @后缀生成地址，不受 iCloud 速率限制。", "Generates 8–12 alphanumeric aliases @suffix without iCloud rate limits.") }}
    </p>
  </el-form-item>

  <el-form-item
    v-if="!isCustomMailbox"
    class="form-span"
    :label="t('accountsSec.form.roleLabel', {}, '账号角色')"
    prop="accountRole"
  >
    <el-segmented
      v-model="form.accountRole"
      :options="[
        { label: t('accountsSec.form.rolePrimaryOpt', {}, 'Apple 主号（独立订阅 / 家庭共享）'), value: 'primary' },
        { label: t('accountsSec.form.roleMemberOpt', {}, '家庭子号（加入家庭共享）'), value: 'member' },
      ]"
      block
    />
  </el-form-item>
</template>

<script setup>
import * as i18nMod from "../../i18n/index.js";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (_i18n ? _i18n.t(key, params, fallback) : fallback || key);
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : zh);

defineProps({
  form: { type: Object, required: true },
  isCustomMailbox: { type: Boolean, default: false },
  emailLocked: { type: Boolean, default: false },
});
</script>
