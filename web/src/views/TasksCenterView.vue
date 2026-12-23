<template>
  <section class="page-stack tasks-center-page" aria-labelledby="tasks-center-title">
    <!-- v-if="isInitialLoading"><span class="tasks-kpi-skeleton">加载中…</span> <template v-if="itemsLoading && itemsTotal <= 0">加载中…</template> -->
    <SectionHeader id="tasks-center-title" class="lg-crystal-bar lg-conic-rim" :title="t('tasksSec.title')" :description="t('tasksSec.subtitle')">
      <template #actions>
        <el-button :icon="Refresh" :loading="loading" @click="refreshTasks()">{{ t("tasksSec.refreshBtn") }}</el-button>
        <el-button type="primary" :icon="Plus" @click="openCreateBatchDrawer">{{ t("tasksSec.newTaskBtn") }}</el-button>
      </template>
    </SectionHeader>

    <RequestAlert v-if="error" :error="error" closable @close="error = null" />

    <div class="tasks-kpi-grid lg-tabular tabular-nums" :aria-busy="loading ? 'true' : 'false'">
      <div class="tasks-kpi-card lg-crystal-card lg-conic-rim">
        <span class="field-help">{{ t("tasksSec.kpiBatchQueue") }}</span>
        <strong v-if="isInitialLoading"><span class="tasks-kpi-skeleton">{{ t("common.loading") }}</span></strong>
        <strong v-else>{{ t("tasksSec.kpiRunningOfTotal", { active: formatNumber(activeBatchCount), total: formatNumber(jobsTotal) }) }}</strong>
        <small v-if="isInitialLoading" class="field-help">{{ t("tasksSec.kpiSyncingQueue") }}</small>
        <small v-else-if="deadLetterCount > 0" class="tasks-kpi-card__danger">{{ t("tasksSec.kpiDeadLetterPending", { n: formatNumber(deadLetterCount) }) }}</small>
        <small v-else class="field-help">{{ t("tasksSec.kpiNoDeadLetter") }}</small>
        <small v-if="!isInitialLoading && summaryTimestampText" class="field-help tasks-kpi-ts">{{ summaryTimestampText }}</small>
      </div>

      <div class="tasks-kpi-card lg-crystal-card lg-conic-rim">
        <span class="field-help">{{ t("tasksSec.kpiAsyncDelete") }}</span>
        <strong v-if="isInitialLoading"><span class="tasks-kpi-skeleton">{{ t("common.loading") }}</span></strong>
        <strong v-else>{{ deletionSummaryTitle }}</strong>
        <small class="field-help">{{ isInitialLoading ? t("tasksSec.kpiReadingDelete") : deletionSummarySub }}</small>
        <small v-if="!isInitialLoading && deletionTimestampText" class="field-help tasks-kpi-ts">{{ deletionTimestampText }}</small>
      </div>

      <div class="tasks-kpi-card lg-crystal-card lg-conic-rim">
        <span class="field-help">{{ t("tasksSec.kpiKeyRotation") }}</span>
        <strong v-if="isInitialLoading"><span class="tasks-kpi-skeleton">{{ t("common.loading") }}</span></strong>
        <strong v-else>{{ rotationSummaryTitle }}</strong>
        <small class="field-help">{{ isInitialLoading ? t("tasksSec.kpiReadingKeyring") : rotationSummarySub }}</small>
        <small v-if="!isInitialLoading && rotationTimestampText" class="field-help tasks-kpi-ts">{{ rotationTimestampText }}</small>
      </div>

      <div id="tasks-scheduler-card" class="tasks-kpi-card lg-crystal-card lg-conic-rim" :class="{ 'is-focused-card': schedulerFocused }">
        <span class="field-help">{{ t("tasksSec.kpiScheduler") }}</span>
        <strong v-if="isInitialLoading || (!metrics && loading)"><span class="tasks-kpi-skeleton">{{ t("common.loading") }}</span></strong>
        <strong v-else-if="runtimePosture.hasSplitSchedule && schedulerRunning === 0 && runtimePosture.daemonDuePending === 0 && runtimePosture.daemonScheduledPeriodic > 0 && runtimePosture.daemonFailed === 0">
          {{ t("tasksSec.kpiRunningScheduled", { running: formatNumber(schedulerRunning), scheduled: formatNumber(runtimePosture.daemonScheduledPeriodic) }) }}
        </strong>
        <strong v-else-if="runtimePosture.hasSplitSchedule">
          {{ t("tasksSec.kpiRunningQueued", { running: formatNumber(schedulerRunning), queued: formatNumber(runtimePosture.daemonDuePending) }) }}
        </strong>
        <strong v-else-if="schedulerRunning === 0 && schedulerPending > 0 && runtimePosture.daemonFailed === 0">
          {{ t("tasksSec.kpiRunningScheduled", { running: formatNumber(schedulerRunning), scheduled: formatNumber(schedulerPending) }) }}
        </strong>
        <strong v-else>{{ t("tasksSec.kpiRunningQueued", { running: formatNumber(schedulerRunning), queued: formatNumber(schedulerPending) }) }}</strong>
        <small class="tasks-kpi-card__link" @click="router.push({ name: 'records', query: { tab: 'sync' } })">
          <template v-if="runtimePosture.daemonScheduledPeriodic > 0">{{ t("tasksSec.kpiPeriodicPrefix", { n: formatNumber(runtimePosture.daemonScheduledPeriodic) }) }}</template>{{ t("tasksSec.kpiViewSyncLogs") }}
        </small>
      </div>
    </div>

    <section class="lg-crystal-tray tasks-runtime-strip lg-tabular tabular-nums" aria-labelledby="tasks-runtime-strip-heading">
      <div class="tasks-runtime-strip__head lg-crystal-bar lg-conic-rim">
        <div class="tasks-runtime-strip__title-group">
          <h3 id="tasks-runtime-strip-heading">{{ tt("后台常驻调度与实时队列态势", t("tasksSec.runtimeHeading")) }}</h3>
          <span class="lg-badge" :class="runtimePosture.openCircuits > 0 || runtimePosture.daemonFailed > 0 ? 'lg-badge--warn' : 'lg-badge--ok'">
            {{ runtimePosture.hasMetrics ? (runtimePosture.openCircuits > 0 ? t("tasksSec.badgeCircuitOpen", { n: formatNumber(runtimePosture.openCircuits) }) : t("tasksSec.badgeDaemonOnline")) : t("tasksSec.badgeWaitingMetrics") }}
          </span>
          <span v-if="!isInitialLoading && summaryTimestampText" class="field-help tasks-kpi-ts">{{ summaryTimestampText }}</span>
        </div>
        <div class="tasks-runtime-strip__links">
          <el-button size="small" type="primary" link @click="router.push({ name: 'records', query: { tab: 'sync' } })">{{ tt("查看同步运行日志 ↗", t("tasksSec.linkSyncLogs")) }}</el-button>
          <el-button size="small" link @click="router.push({ name: 'records', query: { tab: 'runtime' } })">{{ t("tasksSec.linkRuntimeLogs") }}</el-button>
        </div>
      </div>

      <div class="tasks-runtime-strip__grid">
        <div class="tasks-runtime-item lg-crystal-card lg-conic-rim">
          <span class="field-help">{{ t("tasksSec.rtSyncWorkersLabel") }}</span>
          <strong>{{ t("tasksSec.rtSyncWorkersVal", { active: formatNumber(runtimePosture.syncWorkersActive), ready: formatNumber(runtimePosture.syncReadyChannels) }) }}</strong>
          <small class="field-help">
            {{
              runtimePosture.imapTotalAcquires === 0 || (runtimePosture.syncReuseRatePct === 0 && runtimePosture.apsConnected > 0 && runtimePosture.syncWorkersActive === 0)
                ? t("tasksSec.rtPushDriven")
                : runtimePosture.syncReuseRatePct !== null
                  ? t("tasksSec.rtImapReuse", { pct: runtimePosture.syncReuseRatePct })
                  : t("tasksSec.rtAdaptivePacing")
            }}
          </small>
        </div>
        <div class="tasks-runtime-item lg-crystal-card lg-conic-rim">
          <span class="field-help">{{ t("tasksSec.rtAutoCreateLabel") }}</span>
          <strong>{{ t("tasksSec.rtAutoCreateVal", { running: formatNumber(runtimePosture.autoCreateRunning), pending: formatNumber(runtimePosture.autoCreatePending) }) }}</strong>
          <small class="field-help">{{ t("tasksSec.rtAutoCreateSub", { n: formatNumber(runtimePosture.autoCreateReadyAccounts) }) }}</small>
        </div>
        <div class="tasks-runtime-item lg-crystal-card lg-conic-rim">
          <span class="field-help">{{ t("tasksSec.rtWebhookLabel") }}</span>
          <strong>{{ t("tasksSec.rtWebhookVal", { n: formatNumber(runtimePosture.webhookAndMailPending) }) }}</strong>
          <small class="field-help">{{ t("tasksSec.rtWebhookSub", { n: formatNumber(runtimePosture.apsConnected) }) }}</small>
        </div>
        <div class="tasks-runtime-item lg-crystal-card lg-conic-rim">
          <span class="field-help">{{ t("tasksSec.rtKeepaliveLabel") }}</span>
          <strong v-if="runtimePosture.daemonScheduledPeriodic > 0">
            {{ t("tasksSec.rtKeepaliveSplitVal", { running: formatNumber(runtimePosture.daemonRunning), queued: formatNumber(runtimePosture.daemonDuePending), periodic: formatNumber(runtimePosture.daemonScheduledPeriodic) }) }}
          </strong>
          <strong v-else-if="runtimePosture.daemonRunning === 0 && runtimePosture.daemonPending > 0 && runtimePosture.daemonFailed === 0">
            {{ t("tasksSec.rtKeepalivePeriodicVal", { running: formatNumber(runtimePosture.daemonRunning), periodic: formatNumber(runtimePosture.daemonPending) }) }}
          </strong>
          <strong v-else>{{ t("tasksSec.kpiRunningQueued", { running: formatNumber(runtimePosture.daemonRunning), queued: formatNumber(runtimePosture.daemonPending) }) }}</strong>
          <small v-if="runtimePosture.daemonFailed > 0" class="tasks-kpi-card__danger">
            {{ t("tasksSec.rtKeepaliveFailedSub", { n: formatNumber(runtimePosture.daemonFailed) }) }}
          </small>
          <small v-else class="field-help">{{ t("tasksSec.rtKeepaliveHealthySub") }}</small>
        </div>
      </div>
    </section>

    <section class="lg-crystal-tray tasks-panel tasks-panel--tray" aria-labelledby="batch-jobs-heading">
      <header class="tasks-panel__head list-sticky-toolbar lg-crystal-bar lg-conic-rim">
        <div>
          <div class="tasks-panel__title-row">
            <h3 id="batch-jobs-heading">{{ t("tasksSec.queuePanelTitle") }}</h3>
            <span v-if="showCompletedSpecializedBridge" class="lg-badge lg-badge--info lg-tabular tabular-nums">
              {{ tt(`分片队列 0 · 下方专项已完成 ${completedSpecializedCount} 项`, `0 sharded · ${completedSpecializedCount} completed specialized below`) }}
            </span>
          </div>
          <p class="field-help">{{ showCompletedSpecializedBridge ? completedSpecializedBridgeText : t("tasksSec.queuePanelSub") }}</p>
        </div>
        <div class="tasks-toolbar-controls">
          <div class="tasks-filter-pills" role="group" :aria-label="t('tasksSec.filterAria')">
            <button v-for="opt in statusFilters" :key="opt.value" type="button" class="tasks-pill lg-tabular tabular-nums" :class="{ 'is-active': statusFilter === opt.value }" @click="applyStatusFilter(opt.value)">
              {{ opt.label }}
            </button>
          </div>
          <div class="list-sort-bar" role="group" :aria-label="t('tasksSec.sortAria')">
            <span class="list-sort-bar__label">{{ t("tasksSec.sortLabel") }}</span>
            <SortableColumnHeader v-for="col in taskSortOptions" :key="col.key" :label="col.label" :sort-key="col.key" :active-sort="jobsSortBy" :active-order="jobsSortOrder" pill @sort-change="setJobsSort" />
          </div>
        </div>
      </header>

      <div v-if="highlightedJobId" class="tasks-focus-banner lg-crystal-subrow lg-tabular tabular-nums" role="status">
        <span>
          {{ t("tasksSec.focusedJobLabel") }}<strong>{{ formatFocusedJobLabel(highlightedJobId) }}</strong>
          <button type="button" class="tasks-id-copy" :title="`${t('tasksSec.shortIdCopyTitle')} (${highlightedJobId})`" @click="handleCopyJobId(highlightedJobId)">⧉</button>
        </span>
        <el-button size="small" text type="primary" @click="clearJobFocus">{{ t("tasksSec.clearFocusBtn") }}</el-button>
      </div>

      <div v-if="(loading || !hasLoadedOnce) && visibleJobs.length === 0 && !error" class="loading-panel lg-crystal-panel lg-conic-rim">
        <GlassSkeleton variant="table" :rows="4" :label="t('tasksSec.loadingQueueAria')" />
      </div>

      <EmptyState v-else-if="visibleJobs.length === 0" class="empty-state--compact tasks-empty-compact lg-crystal-card lg-conic-rim" :title="emptyQueueResolvedTitle" :description="emptyQueueResolvedHint">
        <p v-if="summaryTimestampText" class="field-help tasks-kpi-ts">{{ summaryTimestampText }}</p>
        <el-button type="primary" @click="openCreateBatchDrawer">{{ t("tasksSec.startFirstTaskBtn") }}</el-button>
      </EmptyState>

      <div v-else class="tasks-job-list lg-crystal-panel lg-conic-rim">
        <article
          v-for="(job, jobIdx) in visibleJobs" :id="`task-job-${job.id}`" :key="job.id" class="tasks-job-row lg-crystal-subrow"
          :class="{ 'is-highlighted': String(job.id) === String(highlightedJobId) || job._pinnedCrossPage, 'lg-completed-item': isCompletedJob(job.status) }"
        >
          <div class="tasks-job-row__top">
            <div class="tasks-job-row__titles">
              <strong class="tasks-job-id-group">
                <span class="lg-tabular tabular-nums">{{ formatFriendlyJobHeading(job, jobIdx) }}</span>
                <button type="button" class="tasks-id-copy" :title="`${t('tasksSec.shortIdCopyTitle')} (${job.id})`" :aria-label="t('tasksSec.shortIdCopyTitle')" @click.stop="handleCopyJobId(job.id)">
                  <el-icon><CopyDocument /></el-icon>
                </button>
              </strong>
              <span v-if="job._pinnedCrossPage" class="lg-badge lg-badge--info">{{ t("tasksSec.crossPageBadge") }}</span>
              <CompletionBadge
                v-if="isCompletedJob(job.status)"
                :timestamp="resolveJobFinishedAt(job)"
                :fallback-zh="statusMeta(job.status).label"
                :fallback-en="statusMeta(job.status).label"
                :just-completed="taskCompletionShimmer.isShining(`job:${job.id}`)"
              />
              <span v-else class="lg-badge" :class="statusMeta(job.status).badgeTone">{{ statusMeta(job.status).label }}</span>
              <span v-if="job.dead_letter_items > 0" class="lg-badge lg-badge--err lg-tabular tabular-nums">{{ t("tasksSec.deadLetterBadge", { n: formatNumber(job.dead_letter_items) }) }}</span>
            </div>
            <div class="tasks-job-timestamps field-help lg-tabular tabular-nums">
              <span>{{ tt("创建时间", "Created") }} {{ formatSpecializedCreatedLabel(job) }}</span>
              <span>· {{ tt("开始时间", "Started") }} {{ formatJobStartedLabel(job) }}</span>
              <span>· {{ tt("完成时间", "Finished") }} {{ formatSpecializedFinishedLabel(job) }}</span>
            </div>
          </div>

          <div class="tasks-progress-row lg-tabular tabular-nums">
            <SegmentedBatchProgress :completed="Number(job.completed_items ?? 0)" :total="Math.max(1, Number(job.total_items ?? 0))" :shard-size="Math.max(1, Number(job.shard_size ?? 10))" :status="job.status" :batch-label-formatter="(cur, total) => tt(`第 ${cur}/${total} 批`, `Batch ${cur}/${total}`)" />
            <span>
              {{ t("tasksSec.progressSummary", { done: formatNumber(job.completed_items ?? 0), total: formatNumber(job.total_items ?? 0), pct: Math.round(Number(job.progress_pct) || 0), ok: formatNumber(job.succeeded_items ?? 0), shard: formatNumber(job.shard_size ?? 10) }) }}
            </span>
          </div>

          <p v-if="job.last_error" class="tasks-job-row__err">{{ localizeTaskError(job.last_error) }}</p>

          <div class="tasks-job-row__actions">
            <template v-if="canControlJob(job)">
              <el-button v-if="job.status === 'queued' || job.status === 'running'" size="small" :loading="actingJobId === job.id" @click="runJobAction(job.id, 'pause')">{{ t("tasksSec.pauseBtn") }}</el-button>
              <el-button v-if="job.status === 'paused'" size="small" type="primary" plain :loading="actingJobId === job.id" @click="runJobAction(job.id, 'resume')">{{ t("tasksSec.resumeBtn") }}</el-button>
              <HoldConfirmButton v-if="job.status === 'queued' || job.status === 'running' || job.status === 'paused'" size="small" :label="t('tasksSec.cancelBtn')" :holding-label="tt('继续按住确认取消…', 'Hold to cancel…')" :loading-label="tt('取消中…', 'Cancelling…')" :loading="actingJobId === job.id" @confirm="runJobAction(job.id, 'cancel')" />
              <el-button v-if="job.dead_letter_items > 0 && job.status !== 'running' && job.status !== 'queued'" size="small" type="warning" :loading="actingJobId === job.id" @click="runJobAction(job.id, 'retry-dead-letter')">
                {{ t("tasksSec.retryDeadLetterBtn", { n: formatNumber(job.dead_letter_items) }) }}
              </el-button>
            </template>
            <el-button size="small" link type="primary" @click="toggleJobItems(job.id)">
              {{ expandedJobId === job.id ? t("tasksSec.collapseItemsBtn") : t("tasksSec.expandItemsBtn") }}
            </el-button>
          </div>

          <div v-if="expandedJobId === job.id" class="tasks-subitems">
            <div class="tasks-subitems__head">
              <span class="lg-tabular tabular-nums">
                <template v-if="itemsLoading && itemsTotal <= 0">{{ t("common.loading") }}</template>
                <template v-else>{{ t("tasksSec.subitemsSummary", { total: formatNumber(itemsTotal), range: itemsTotal > 0 ? t("tasksSec.subitemsRange", { start: formatNumber(itemsRangeStart), end: formatNumber(itemsRangeEnd) }) : "", refreshing: itemsLoading ? t("tasksSec.subitemsRefreshing") : "" }) }}</template>
              </span>
              <el-checkbox v-model="deadLetterOnly" size="small" @change="reloadExpandedItems()">{{ t("tasksSec.deadLetterOnlyLabel") }}</el-checkbox>
            </div>
            <div v-if="itemsLoading" class="field-help">{{ t("tasksSec.loadingItems") }}</div>
            <div v-else-if="jobItems.length === 0" class="field-help">{{ t("tasksSec.emptyItems") }}</div>
            <div v-else class="tasks-subitems__list">
              <div v-for="item in jobItems" :key="item.id" class="tasks-subitem lg-crystal-subrow lg-tabular tabular-nums">
                <div class="tasks-subitem__main">
                  <strong>#{{ item.seq }} {{ item.target_label || t("tasksSec.targetFallback", { id: item.target_id || item.account_id }) }}</strong>
                  <el-tag size="small" effect="plain">{{ taskItemStatusLabel(item.status) }}</el-tag>
                </div>
                <div class="tasks-subitem__meta">
                  <span>{{ t("tasksSec.attemptsSummary", { cur: item.attempts ?? 0, max: item.max_attempts ?? 3 }) }}</span>
                  <span v-if="item.result_summary">{{ localizeTaskError(item.result_summary) }}</span>
                  <span v-if="item.error_message" class="tasks-subitem__err" :title="item.error_code || undefined">{{ localizeTaskError(item.error_message) }}</span>
                </div>
              </div>
            </div>
            <ListPagination :page="itemsPage" :current-page="itemsPage" :page-size="itemsPageSize" :page-sizes="[20, 50, 100]" :allow-all="false" :total="itemsTotal" :loading="itemsLoading" :aria-label="t('tasksSec.itemsPaginationAria')" @change="setItemsPage" @size-change="setItemsPageSize" />
          </div>
        </article>

        <ListPagination :page="jobsPage" :current-page="jobsPage" :page-size="jobsPageSize" :page-sizes="[20, 50, 100]" :allow-all="false" :total="jobsTotal" :loading="loading" :aria-label="t('tasksSec.jobsPaginationAria')" @change="setJobsPage" @size-change="setJobsPageSize" />
      </div>
    </section>

    <div class="tasks-secondary-grid">
      <section class="lg-crystal-panel lg-conic-rim tasks-panel" aria-labelledby="alias-deletion-heading">
        <header class="tasks-panel__head">
          <div>
            <h3 id="alias-deletion-heading">{{ t("tasksSec.deletionPanelTitle") }}</h3>
            <p class="field-help">{{ t("tasksSec.deletionPanelSub") }}</p>
          </div>
          <el-button size="small" plain @click="router.push({ name: 'aliases' })">
            {{ t("tasksSec.goAliasesBtn") }}
          </el-button>
        </header>

        <div v-if="latestDeletionJob?.jobId" class="tasks-box lg-crystal-subrow lg-tabular tabular-nums" :class="{ 'lg-completed-item': isCompletedJob(latestDeletionJob.status) }">
          <div class="tasks-box__row">
            <strong class="tasks-job-id-group">
              <span>{{ formatDeletionJobHeading(latestDeletionJob) }}</span>
              <button type="button" class="tasks-id-copy" :title="`${t('tasksSec.shortIdCopyTitle')} (${latestDeletionJob.jobId})`" @click="handleCopyJobId(latestDeletionJob.jobId)">
                <el-icon><CopyDocument /></el-icon>
              </button>
            </strong>
            <CompletionBadge
              v-if="isCompletedJob(latestDeletionJob.status)"
              :timestamp="resolveJobFinishedAt(latestDeletionJob)"
              :fallback-zh="deletionStatusLabel(latestDeletionJob.status)"
              :fallback-en="deletionStatusLabel(latestDeletionJob.status)"
              :just-completed="taskCompletionShimmer.isShining(`del:${latestDeletionJob.jobId}`)"
            />
            <el-tag v-else :type="deletionStatusTag(latestDeletionJob.status)" size="small">{{ deletionStatusLabel(latestDeletionJob.status) }}</el-tag>
          </div>
          <p class="field-help">
            {{ t("tasksSec.deletionDetailLine", { done: formatNumber(latestDeletionJob.processed ?? 0), total: formatNumber(latestDeletionJob.requested ?? 0), deleted: formatNumber(latestDeletionJob.deleted ?? 0), failed: formatNumber(latestDeletionJob.failed ?? 0) }) }}
          </p>
          <div class="tasks-job-timestamps field-help lg-tabular tabular-nums">
            <span>{{ tt("创建时间", "Created") }} {{ formatSpecializedCreatedLabel(latestDeletionJob) }}</span>
            <span>· {{ tt("开始时间", "Started") }} {{ formatSpecializedStartedLabel(latestDeletionJob) }}</span>
            <span>· {{ tt("完成时间", "Finished") }} {{ formatSpecializedFinishedLabel(latestDeletionJob) }}</span>
          </div>
        </div>
        <p v-else-if="isInitialLoading" class="field-help">{{ t("tasksSec.kpiReadingDelete") }}</p>
        <p v-else class="field-help">{{ t("tasksSec.deletionEmpty") }}</p>
      </section>

      <section class="lg-crystal-panel lg-conic-rim tasks-panel" aria-labelledby="key-rotation-heading">
        <header class="tasks-panel__head">
          <div>
            <h3 id="key-rotation-heading">{{ t("tasksSec.rotationPanelTitle") }}</h3>
            <p class="field-help">{{ t("tasksSec.rotationPanelSub") }}</p>
          </div>
          <el-button size="small" type="primary" plain @click="router.push({ name: 'security', query: { tab: 'keyring' } })">{{ t("tasksSec.goKeyringBtn") }}</el-button>
        </header>

        <div v-if="latestRotationJob" class="tasks-box lg-crystal-subrow lg-tabular tabular-nums" :class="{ 'lg-completed-item': isCompletedJob(latestRotationJob.status) }">
          <div class="tasks-box__row">
            <strong>{{ t("tasksSec.targetKeyLabel") }} <code>{{ formatTaskKeyLabel(latestRotationJob.target_key_id || keyRotation?.active_key_id) }}</code></strong>
            <CompletionBadge
              v-if="isCompletedJob(latestRotationJob.status)"
              :timestamp="resolveJobFinishedAt(latestRotationJob)"
              :fallback-zh="rotationStatusLabel(latestRotationJob.status)"
              :fallback-en="rotationStatusLabel(latestRotationJob.status)"
              :just-completed="taskCompletionShimmer.isShining(`rot:${latestRotationJob.id || latestRotationJob.target_key_id || 'latest'}`)"
            />
            <el-tag v-else :type="rotationStatusTag(latestRotationJob.status)" size="small">{{ rotationStatusLabel(latestRotationJob.status) }}</el-tag>
          </div>
          <p class="field-help">
            {{ tt(`凭据列游标已扫描 ${formatNumber(rotationCounts.processed)} / ${formatNumber(rotationCounts.total)}（重加密 ${formatNumber(rotationCounts.rotated)} · 原已最新 ${formatNumber(rotationCounts.alreadyCurrent)}）`, t("tasksSec.rotationScanSummary", { processed: formatNumber(rotationCounts.processed), total: formatNumber(rotationCounts.total), rotated: formatNumber(rotationCounts.rotated), alreadyCurrent: formatNumber(rotationCounts.alreadyCurrent) })) }}
            <template v-if="latestRotationJob.last_error || latestRotationJob.last_error_message">
              {{ t("tasksSec.rotationErrPrefix", { err: localizeTaskError(latestRotationJob.last_error || latestRotationJob.last_error_message) }) }}
            </template>
          </p>
          <div class="tasks-job-timestamps field-help lg-tabular tabular-nums">
            <span>{{ tt("创建时间", "Created") }} {{ formatSpecializedCreatedLabel(latestRotationJob) }}</span>
            <span>· {{ tt("开始时间", "Started") }} {{ formatSpecializedStartedLabel(latestRotationJob) }}</span>
            <span>· {{ tt("完成时间", "Finished") }} {{ formatSpecializedFinishedLabel(latestRotationJob) }}</span>
          </div>
        </div>
        <p v-else-if="isInitialLoading" class="field-help">{{ t("tasksSec.kpiReadingKeyring") }}</p>
        <p v-else class="field-help">
          {{ t("tasksSec.rotationIdleLine") }}<code>{{ formatTaskKeyLabel(keyRotation?.active_key_id) }}</code>{{ t("tasksSec.rotationNoActiveJob") }}
        </p>
      </section>
    </div>
  </section>
</template>

<script setup>
import { CopyDocument, Plus, Refresh } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, nextTick, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";

import { listBatchJobs } from "../api/admin.js";
import EmptyState from "../components/EmptyState.vue";
import ListPagination from "../components/ListPagination.vue";
import RequestAlert from "../components/RequestAlert.vue";
import SectionHeader from "../components/SectionHeader.vue";
import SortableColumnHeader from "../components/SortableColumnHeader.vue";
import CompletionBadge from "../components/common/CompletionBadge.vue";
import GlassSkeleton from "../components/common/GlassSkeleton.vue";
import HoldConfirmButton from "../components/common/HoldConfirmButton.vue";
import SegmentedBatchProgress from "../components/common/SegmentedBatchProgress.vue";
import { summarizeBackgroundRuntime, useTasksCenterState } from "../composables/tasks/useTasksCenterState.js";
import { useI18n } from "../i18n/index.js";
import { clearIslandActivity, reportIslandActivity } from "../stores/activityIsland.js";
import { useAuth } from "../stores/auth.js";
import { openBatchCenter } from "../stores/batchCenter.js";
import { BATCH_KIND_META, BATCH_STATUS_META } from "../utils/accountRoi.js";
import { formatKeyringIdLabel } from "../utils/audit.js";
import { copyText } from "../utils/clipboard.js";
import { useCompletionShimmer } from "../utils/completionState.js";
import { resolveKeyRotationJobCounts } from "../utils/cryptoCutover.js";
import { formatNumber, formatTime } from "../utils/format.js";
import {
  extractClockHm,
  formatTaskCreatedLabel,
  formatTaskFinishedLabel,
  formatTaskStartedLabel,
  isCompletedJob,
  pickJobTs,
  resolveJobCreatedAt,
  resolveJobFinishedAt,
  resolveJobUpdatedAt,
} from "../utils/taskLifecycleTimestamps.js";

defineOptions({ name: "TasksCenterView" });

const { t, tt, isEnglish } = useI18n();
const route = useRoute();
const router = useRouter();
const auth = useAuth();

const taskSortOptions = computed(() => [
  { key: "id", label: t("tasksSec.sortId") },
  { key: "kind", label: t("tasksSec.sortKind") },
  { key: "status", label: t("tasksSec.sortStatus") },
  { key: "total_count", label: t("tasksSec.sortTotal") },
  { key: "created_at", label: t("tasksSec.sortCreatedAt") },
  { key: "updated_at", label: t("tasksSec.sortUpdatedAt") },
]);

const statusFilters = computed(() => [
  { label: t("tasksSec.filterAll"), value: "" },
  { label: t("tasksSec.filterRunning"), value: "running" },
  { label: t("tasksSec.filterQueued"), value: "queued" },
  { label: t("tasksSec.filterPaused"), value: "paused" },
  { label: t("tasksSec.filterDeadLetter"), value: "dead_letter" },
  { label: t("tasksSec.filterCompleted"), value: "completed" },
]);

const {
  loading, error, statusFilter, visibleJobs, jobsTotal, jobsPage, jobsPageSize, jobsSortBy, jobsSortOrder,
  activeBatchCount, deadLetterCount, actingJobId, expandedJobId, deadLetterOnly, jobItems, itemsTotal,
  itemsPage, itemsPageSize, itemsRangeStart, itemsRangeEnd, itemsLoading, latestDeletionJob, keyRotation,
  metrics, highlightedJobId, liveRefresh, canControlJob, loadAll, toggleJobItems, reloadExpandedItems,
  setJobsPage, setJobsPageSize, setItemsPage, setItemsPageSize, setJobsSort, applyStatusFilter, clearJobFocus, runJobAction,
} = useTasksCenterState({
  auth,
  routeJobIdGetter: () => route.query?.job_id,
  onClearRouteJobId: () => {
    const query = { ...route.query };
    delete query.job_id;
    void router.replace({ name: "tasks", query });
  },
});

// Lifecycle timestamp keys resolved strictly via taskLifecycleTimestamps (started_at / startedAt / completed_at / completedAt) without created_at fallback.
const formatJobStartedLabel = (job) =>
  formatTaskStartedLabel(job, {
    tt,
    notStartedLabel: tt("未启动", "Not started"),
    pendingLabel: tt("待启动", "Pending"),
  });
const formatSpecializedCreatedLabel = (job) => formatTaskCreatedLabel(job);
const formatSpecializedStartedLabel = (job) => formatJobStartedLabel(job);
const formatSpecializedFinishedLabel = (job) => formatTaskFinishedLabel(job, { tt });
const taskCompletionShimmer = useCompletionShimmer();

function isSimpleNumericId(rawId) {
  const clean = String(rawId ?? "").trim().replace(/^#/, "");
  return /^\d{1,5}$/.test(clean);
}

function formatFriendlyJobHeading(job, idx = 0) {
  const label = kindMeta(job?.kind).label || tt("批量任务", "Batch Task");
  const cleanId = String(job?.id ?? "").trim().replace(/^#/, "");
  if (isSimpleNumericId(cleanId)) return `${label} · #${cleanId}`;
  const hm = extractClockHm(resolveJobCreatedAt(job) || resolveJobUpdatedAt(job));
  return hm ? `${label} · ${hm}` : `${label} · #${idx + 1}`;
}

function formatFocusedJobLabel(rawId) {
  const idx = visibleJobs.value.findIndex((j) => String(j?.id) === String(rawId));
  if (idx >= 0) return formatFriendlyJobHeading(visibleJobs.value[idx], idx);
  const clean = String(rawId ?? "").trim().replace(/^#/, "");
  return isSimpleNumericId(clean) ? `#${clean}` : tt("当前定位批量任务", "Selected Batch Task");
}

function formatDeletionJobHeading(delJob) {
  const clean = String(delJob?.jobId ?? "").trim().replace(/^#/, "");
  if (isSimpleNumericId(clean)) return `${t("tasksSec.jobNumberLabel")} #${clean}`;
  const hm = extractClockHm(pickJobTs(delJob, "created_at", "createdAt", "updated_at", "updatedAt", "finished_at", "finishedAt"));
  return hm ? tt(`批量清理任务 · ${hm}`, `Async Cleanup · ${hm}`) : tt("批量清理任务", "Async Cleanup Task");
}

async function handleCopyJobId(rawId) {
  const full = String(rawId ?? "").trim().replace(/^#/, "");
  if (!full) return;
  try {
    await copyText(full);
    ElMessage.success(t("tasksSec.copiedJobId"));
  } catch {
    // ignore clipboard error
  }
}

function localizeTaskError(text) {
  const raw = String(text ?? "").trim();
  if (!raw || !isEnglish.value || !/[\u4e00-\u9fff]/.test(raw)) return raw;
  return raw
    .replace(/已完成/g, "Completed")
    .replace(/成功/g, "Succeeded")
    .replace(/失败/g, "Failed")
    .replace(/超时/g, "Timed out")
    .replace(/主号/g, "Account");
}

const latestRotationJob = computed(() => keyRotation.value?.job ?? keyRotation.value?.latest_job ?? null);
watch(
  [visibleJobs, latestDeletionJob, latestRotationJob],
  () => {
    const entries = (visibleJobs.value || []).map((job) => ({
      key: `job:${job?.id}`,
      completed: isCompletedJob(job?.status),
    }));
    if (latestDeletionJob.value?.jobId) {
      entries.push({
        key: `del:${latestDeletionJob.value.jobId}`,
        completed: isCompletedJob(latestDeletionJob.value.status),
      });
    }
    if (latestRotationJob.value) {
      const rot = latestRotationJob.value;
      entries.push({
        key: `rot:${rot.id || rot.target_key_id || "latest"}`,
        completed: isCompletedJob(rot.status),
      });
    }
    taskCompletionShimmer.observe(entries);
    const activeJob = (visibleJobs.value || []).find((j) => j?.status === "running" || j?.status === "queued");
    if (activeJob) reportIslandActivity({ id: "tasks-center-active", kind: "batch", status: "running", label: tt(`分片队列 ${activeJob.completed_items ?? 0}/${activeJob.total_items ?? 0}`, `Queue ${activeJob.completed_items ?? 0}/${activeJob.total_items ?? 0}`), progressPct: Number(activeJob.progress_pct) || 0 });
    else clearIslandActivity("tasks-center-active");
  },
  { immediate: true, deep: false },
);
const rotationCounts = computed(() => resolveKeyRotationJobCounts(latestRotationJob.value));
const completedSpecializedCount = computed(() =>
  (latestDeletionJob.value?.jobId && isCompletedJob(latestDeletionJob.value.status) ? 1 : 0) +
  (latestRotationJob.value && isCompletedJob(latestRotationJob.value.status) ? 1 : 0),
);
const showCompletedSpecializedBridge = computed(
  () => isCompletedJob(statusFilter.value) && visibleJobs.value.length === 0 && completedSpecializedCount.value > 0,
);
const completedSpecializedBridgeText = computed(() =>
  tt(
    `当前无分片批任务记录；下方专项任务已完成 ${formatNumber(completedSpecializedCount.value)} 项`,
    `No sharded batch jobs; ${formatNumber(completedSpecializedCount.value)} completed specialized job(s) listed below`,
  ),
);
const emptyQueueResolvedTitle = computed(() =>
  showCompletedSpecializedBridge.value ? tt("当前无已完成的分片批任务", "No completed sharded batch jobs") : t("tasksSec.emptyQueueTitle"),
);
const emptyQueueResolvedHint = computed(() =>
  showCompletedSpecializedBridge.value ? completedSpecializedBridgeText.value : t("tasksSec.emptyQueueHint"),
);
const runtimePosture = computed(() => summarizeBackgroundRuntime(metrics.value));
const schedulerRunning = computed(() => Math.max(0, Number(metrics.value?.jobs?.running) || 0));
const schedulerPending = computed(() => Math.max(0, Number(metrics.value?.jobs?.pending) || 0));

const deletionSummaryTitle = computed(() => {
  if (!latestDeletionJob.value?.jobId) return t("tasksSec.kpiDeleteIdle");
  return deletionStatusLabel(latestDeletionJob.value.status);
});
const deletionSummarySub = computed(() => {
  if (!latestDeletionJob.value?.jobId) return t("tasksSec.kpiDeleteNoRecent");
  const j = latestDeletionJob.value;
  return t("tasksSec.kpiDeleteProgress", {
    done: formatNumber(j.processed ?? 0),
    total: formatNumber(j.requested ?? 0),
    failed: formatNumber(j.failed ?? 0),
  });
});

function formatTaskKeyLabel(rawKid) {
  const clean = String(rawKid ?? "").trim();
  if (!clean) return "-";
  if (clean === "主轮换密钥（当前在用）") return tt("主轮换密钥（当前在用）", "Active Primary Key");
  return formatKeyringIdLabel(clean, isEnglish.value);
}

const rotationSummaryTitle = computed(() => {
  if (latestRotationJob.value?.status) return t("tasksSec.kpiKeyStatusPrefix", { status: rotationStatusLabel(latestRotationJob.value.status) });
  return keyRotation.value?.active_key_id ? t("tasksSec.kpiActiveKeyPrefix", { key: formatTaskKeyLabel(keyRotation.value.active_key_id) }) : t("tasksSec.kpiReady");
});
const rotationSummarySub = computed(() => {
  if (latestRotationJob.value) {
    const c = rotationCounts.value;
    return tt(
      `凭据列游标已扫描 ${formatNumber(c.processed)} / ${formatNumber(c.total)}（重加密 ${formatNumber(c.rotated)} · 原已最新 ${formatNumber(c.alreadyCurrent)}）`,
      t("tasksSec.rotationScanSummary", {
        processed: formatNumber(c.processed),
        total: formatNumber(c.total),
        rotated: formatNumber(c.rotated),
        alreadyCurrent: formatNumber(c.alreadyCurrent),
      }),
    );
  }
  return keyRotation.value?.v2_write_enabled ? t("tasksSec.kpiV2Enabled") : t("tasksSec.kpiCompatMode");
});

function rotationStatusTag(status) {
  const s = String(status || "").toLowerCase();
  if (s === "completed") return "success";
  if (s === "running" || s === "queued") return "warning";
  if (s === "failed") return "danger";
  return "info";
}

const ROTATION_STATUS_LABELS = {
  completed: "已完成", succeeded: "已完成", running: "执行中", queued: "排队中", pending: "待执行",
  retry_wait: "等待重试", retrying: "重试中", paused: "已暂停", dead_letter: "死信待重试", partial_failed: "部分失败",
  failed: "失败", cancelled: "已取消", interrupted: "已中断", skipped: "已跳过", timeout: "已超时", idle: "空闲",
};

const ROTATION_STATUS_I18N_KEYS = {
  completed: "tasksSec.statusCompleted", succeeded: "tasksSec.statusCompleted", running: "tasksSec.statusRunning",
  queued: "tasksSec.statusQueued", pending: "tasksSec.statusPending", retry_wait: "tasksSec.statusRetryWait",
  retrying: "tasksSec.statusRetrying", paused: "tasksSec.statusPaused", dead_letter: "tasksSec.statusDeadLetter",
  partial_failed: "tasksSec.statusPartial", failed: "tasksSec.statusFailed", cancelled: "tasksSec.statusCancelled",
  interrupted: "tasksSec.statusInterrupted", skipped: "tasksSec.statusSkipped", timeout: "tasksSec.statusTimeout", idle: "tasksSec.statusIdle",
};

function rotationStatusLabel(status) {
  const key = String(status || "idle").trim().toLowerCase();
  if (ROTATION_STATUS_I18N_KEYS[key]) return t(ROTATION_STATUS_I18N_KEYS[key]);
  return isEnglish.value ? (key ? key.replaceAll("_", " ") : t("tasksSec.statusIdle")) : ROTATION_STATUS_LABELS[key] || status || t("tasksSec.statusIdle");
}

const KIND_I18N_KEYS = {
  account_doctor: "tasksSec.kindDoctor", account_sync: "tasksSec.kindSync", mail_sync: "tasksSec.kindSync",
  alias_create: "tasksSec.kindAliasCreate", alias_delete: "tasksSec.kindAliasDelete",
  pool_enroll: "tasksSec.kindPoolEnroll", key_reencrypt: "tasksSec.kindKeyReencrypt",
};
function kindMeta(kind) {
  const base = BATCH_KIND_META[kind] || { badgeTone: "lg-badge--info" };
  const i18nKey = KIND_I18N_KEYS[kind];
  const label = i18nKey ? t(i18nKey) : (isEnglish.value ? String(kind || "").replaceAll("_", " ") || t("tasksSec.kindGeneric") : base.label || kind || t("tasksSec.kindGeneric"));
  return { ...base, label };
}
function statusMeta(status) {
  const key = String(status || "").toLowerCase();
  const base = BATCH_STATUS_META[status] || { badgeTone: "lg-badge--info" };
  if (key === "waiting") return { ...base, label: tt("等待恢复（冷却中）", "Waiting (cooling down)") };
  return { ...base, label: ROTATION_STATUS_I18N_KEYS[key] ? t(ROTATION_STATUS_I18N_KEYS[key]) : t("tasksSec.statusUnknown") };
}
function taskItemStatusLabel(status) {
  const key = String(status || "").toLowerCase();
  return ROTATION_STATUS_I18N_KEYS[key] ? t(ROTATION_STATUS_I18N_KEYS[key]) : statusMeta(status).label;
}
function deletionStatusLabel(status) { return rotationStatusLabel(status || "unknown"); }
function deletionStatusTag(status) {
  if (status === "completed") return "success";
  if (status === "running" || status === "queued") return "warning";
  return status === "interrupted" ? "danger" : "info";
}

const hasLoadedOnce = ref(false);
const remoteCheckedAt = ref("");
const remoteLastTaskAt = ref("");
let tasksActive = true;
let timestampController = null;
const isInitialLoading = computed(
  () => (loading.value || !hasLoadedOnce.value) && visibleJobs.value.length === 0 && !metrics.value && !keyRotation.value && !error.value,
);

const effectiveLastTaskAt = computed(() => {
  if (remoteLastTaskAt.value) return remoteLastTaskAt.value;
  return resolveJobUpdatedAt(visibleJobs.value[0]) || resolveJobUpdatedAt(latestDeletionJob.value) || resolveJobUpdatedAt(latestRotationJob.value) || "";
});
const summaryTimestampText = computed(() => {
  if (effectiveLastTaskAt.value) return `${tt("最近任务 ", "Last task ")}${formatTime(effectiveLastTaskAt.value, { seconds: true })}`;
  return remoteCheckedAt.value ? `${tt("状态刷新于 ", "Updated ")}${formatTime(remoteCheckedAt.value, { seconds: true })}` : "";
});
const deletionTimestampText = computed(() => {
  const ts = resolveJobUpdatedAt(latestDeletionJob.value);
  if (ts) return `${tt("最近更新 ", "Updated ")}${formatTime(ts, { seconds: true })}`;
  return remoteCheckedAt.value ? `${tt("状态刷新于 ", "Updated ")}${formatTime(remoteCheckedAt.value, { seconds: true })}` : "";
});
const rotationTimestampText = computed(() => {
  const ts = resolveJobUpdatedAt(latestRotationJob.value);
  if (ts) return `${tt("最近轮换 ", "Last run ")}${formatTime(ts, { seconds: true })}`;
  return remoteCheckedAt.value ? `${tt("状态刷新于 ", "Updated ")}${formatTime(remoteCheckedAt.value, { seconds: true })}` : "";
});
async function syncBatchTimestampsSilent(signal) {
  if (!auth.isAuthenticated?.value) return;
  try {
    const res = await listBatchJobs({ limit: 1, offset: 0 }, { signal });
    if (signal.aborted) return;
    remoteCheckedAt.value = res?.checked_at || new Date().toISOString();
    remoteLastTaskAt.value = res?.last_task_at || "";
  } catch {
    if (!signal.aborted && !remoteCheckedAt.value) remoteCheckedAt.value = new Date().toISOString();
  }
}
async function refreshTasks({ silent = false } = {}) {
  if (!tasksActive) return;
  timestampController?.abort();
  timestampController = new AbortController();
  const { signal } = timestampController;
  try { await Promise.all([loadAll({ silent }), syncBatchTimestampsSilent(signal)]); } finally {
    if (!signal.aborted) {
      timestampController = null;
      hasLoadedOnce.value = true;
      if (!remoteCheckedAt.value) remoteCheckedAt.value = new Date().toISOString();
    }
  }
}
function pauseTasks() { tasksActive = false; timestampController?.abort(); }
function openCreateBatchDrawer() { openBatchCenter({ tab: "create" }); }
const schedulerFocused = ref(route.query?.focus === "scheduler");
function applySchedulerFocusIfNeeded() {
  schedulerFocused.value = route.query?.focus === "scheduler";
  if (!schedulerFocused.value) return;
  nextTick(() => tasksActive && schedulerFocused.value && document.getElementById("tasks-scheduler-card")?.scrollIntoView?.({ behavior: "smooth", block: "center" }));
}
watch(() => route.query?.focus, () => { if (tasksActive && (!route.name || route.name === "tasks")) applySchedulerFocusIfNeeded(); });
onMounted(() => { void refreshTasks(); void liveRefresh.start({ immediate: false }); applySchedulerFocusIfNeeded(); });
onActivated(() => {
  if (tasksActive) return;
  tasksActive = true;
  if (!liveRefresh.isRunning()) void liveRefresh.start({ immediate: false });
  void refreshTasks({ silent: hasLoadedOnce.value });
  applySchedulerFocusIfNeeded();
});
onDeactivated(() => { liveRefresh.stop(); });
onDeactivated(pauseTasks);
onBeforeUnmount(pauseTasks);
</script>

<style scoped>
.tasks-center-page { height: auto; min-height: 0; flex: 0 0 auto; }
.tasks-center-page :deep(.empty-state),
.tasks-center-page .loading-panel { height: auto; min-height: 0; flex: 0 0 auto; padding: 20px 18px; }
.tasks-kpi-ts { font-size: 11.5px; margin: 0; }
.tasks-kpi-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(210px, 1fr)); gap: 12px; }
.tasks-kpi-card { padding: 14px 16px; border-radius: 14px; display: flex; flex-direction: column; gap: 5px; transition: border-color 0.2s ease; }
.tasks-kpi-card.is-focused-card { border-color: var(--primary); box-shadow: 0 0 0 2px var(--primary-soft); }
.tasks-kpi-card strong { font-size: 16px; }
.tasks-kpi-skeleton { display: inline-block; min-width: 72px; color: var(--text-secondary); font-weight: 500; animation: tasks-kpi-pulse 1.5s ease-in-out infinite; }
@keyframes tasks-kpi-pulse { 0%, 100% { opacity: 0.92; } 50% { opacity: 0.5; } }
.tasks-job-row__titles .lg-badge { min-width: 64px; justify-content: center; white-space: nowrap; }
.tasks-kpi-card__danger { color: var(--el-color-danger); font-weight: 600; font-size: 12px; }
.tasks-kpi-card__link { color: var(--primary); font-weight: 600; font-size: 12px; cursor: pointer; }
.tasks-runtime-strip { padding: 0; display: flex; flex-direction: column; gap: 10px; }
.tasks-runtime-strip__head { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 12px; padding: 11px 16px; border-radius: 14px; }
.tasks-runtime-strip__title-group { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.tasks-runtime-strip__title-group h3 { margin: 0; font-size: 14px; font-weight: 660; }
.tasks-runtime-strip__links { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 10px; }
.tasks-runtime-strip__grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(195px, 1fr)); gap: 10px; }
.tasks-runtime-item { padding: 11px 14px; border-radius: 12px; display: flex; flex-direction: column; gap: 3px; }
.tasks-runtime-item strong { font-size: 13.5px; }
.tasks-panel { padding: 16px 18px; display: flex; flex-direction: column; gap: 14px; overflow: visible; }
.tasks-panel--tray { padding: 0; }
.tasks-panel__head { display: flex; align-items: flex-start; justify-content: space-between; flex-wrap: wrap; gap: 12px; padding: 12px 16px; border-radius: 16px; }
.tasks-panel__title-row { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; margin-bottom: 4px; }
.tasks-panel:not(.tasks-panel--tray) > .tasks-panel__head { padding: 0; border-radius: 0; }
.tasks-panel__head h3 { margin: 0; font-size: 15px; font-weight: 660; }
.tasks-toolbar-controls { display: flex; flex-direction: column; align-items: flex-end; gap: 8px; }
.tasks-filter-pills { display: flex; flex-wrap: wrap; gap: 6px; }
.tasks-pill { padding: 5px 12px; border-radius: 999px; border: 1px solid var(--border); background: transparent; color: var(--text-secondary); font-size: 12px; cursor: pointer; white-space: nowrap; }
.tasks-pill.is-active { background: var(--primary-soft); color: var(--primary); border-color: var(--primary); font-weight: 600; }
.tasks-focus-banner { display: flex; align-items: center; justify-content: space-between; padding: 8px 12px; border-radius: 10px; font-size: 12.5px; }
.tasks-job-list { display: flex; flex-direction: column; gap: 10px; padding: 14px 16px; border-radius: 16px; }
.tasks-job-row { padding: 13px 15px; border-radius: 12px; display: flex; flex-direction: column; gap: 9px; }
.tasks-job-row.is-highlighted { border-color: var(--primary); box-shadow: 0 0 0 2px var(--primary-soft); }
.tasks-job-row__top { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
.tasks-job-row__titles { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.tasks-job-id-group { display: inline-flex; align-items: center; gap: 5px; }
.tasks-id-copy { display: inline-flex; align-items: center; justify-content: center; padding: 2px 4px; border: 1px solid var(--border); border-radius: 6px; background: transparent; color: var(--text-secondary); font-size: 11px; cursor: pointer; }
.tasks-id-copy:hover { color: var(--primary); border-color: var(--primary); }
.tasks-job-timestamps { display: inline-flex; flex-wrap: wrap; gap: 6px; font-size: 12px; }
.tasks-progress-row { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; font-size: 12px; color: var(--text-secondary); }
.tasks-job-row__err { margin: 0; font-size: 12px; color: var(--el-color-danger); }
.tasks-job-row__actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.tasks-subitems { padding-top: 10px; border-top: 1px dashed var(--border); display: flex; flex-direction: column; gap: 8px; }
.tasks-subitems__head { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; font-size: 12px; }
.tasks-subitems__list { display: flex; flex-direction: column; gap: 6px; max-height: 240px; overflow-y: auto; }
.tasks-subitem { padding: 8px 10px; border-radius: 8px; font-size: 12px; }
.tasks-subitem__main { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.tasks-subitem__meta { display: flex; flex-wrap: wrap; gap: 10px; margin-top: 4px; color: var(--text-muted); }
.tasks-subitem__err { color: var(--el-color-danger); }
.tasks-secondary-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(300px, 1fr)); gap: 14px; }
.tasks-box { padding: 12px 14px; border-radius: 10px; display: flex; flex-direction: column; gap: 6px; }
.tasks-box__row { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
</style>
