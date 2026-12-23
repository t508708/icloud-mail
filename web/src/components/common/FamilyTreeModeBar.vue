<template>
  <div class="family-tree-mode-bar" role="group" :aria-label="tt('列表视图模式', 'List view mode')">
    <el-button-group size="small">
      <el-button
        :type="modelValue === 'tree' ? 'primary' : 'default'"
        :plain="modelValue !== 'tree'"
        data-testid="view-mode-tree"
        @click="selectMode('tree')"
      >
        {{ tt("树状", "Tree") }}
      </el-button>
      <el-button
        :type="modelValue === 'flat' ? 'primary' : 'default'"
        :plain="modelValue !== 'flat'"
        data-testid="view-mode-flat"
        @click="selectMode('flat')"
      >
        {{ tt("平铺", "Flat") }}
      </el-button>
    </el-button-group>
    <el-button
      v-if="modelValue === 'tree' && collapsibleCount > 0"
      size="small"
      plain
      data-testid="tree-toggle-all"
      @click="$emit('toggle-all')"
    >
      {{ allCollapsed ? tt("全部展开", "Expand All") : tt("全部收起", "Collapse All") }}
    </el-button>
  </div>
</template>

<script setup>
import { useI18n } from "../../i18n/index.js";

const props = defineProps({
  modelValue: { type: String, default: "tree" },
  collapsibleCount: { type: Number, default: 0 },
  allCollapsed: { type: Boolean, default: false },
});

const emit = defineEmits(["update:modelValue", "toggle-all"]);
const { tt } = useI18n();

function selectMode(next) {
  if (next === props.modelValue) return;
  emit("update:modelValue", next);
}
</script>

<style scoped>
.family-tree-mode-bar {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-wrap: nowrap;
}
</style>
