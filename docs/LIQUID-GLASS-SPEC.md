# icloud-mail 前端「Liquid Glass」斯涅尔光学折射与交互规范（v2.0）

> 状态：v2.0 全站正式基线（四层正交材质架构、真实斯涅尔定律 SDF 物理透镜、亮/深双模式同权四档场景分型、全站统一滚动条与高可读菜单表面）
> 对应源码：`web/src/styles/liquid-glass.css`、`web/src/utils/liquidGlassSdfLens.js`、`web/src/utils/liquidGlassAutoMount.js`、`web/src/directives/liquidSdfLens.js`、`web/src/composables/useLiquidMotion.js`

## 一、演进背景与四层正交物理模型

本规范对齐 Apple **iOS 26 Liquid Glass** 设计语言，将企业级隐私邮箱与验证码运维控制台定位于**「彩色环境光底板 + 斯涅尔物理漂浮透镜 + 高可读克制信息」**。v2.0 已彻底废弃旧版静态水波噪声滤镜与高不透明度均质磨砂堆叠，将液态玻璃严格拆解为**四层正交、职责互不耦合**的光学通道：

1. **第 1 层：半透环境着色层（Translucent Tint `rgba()`）**
   - 仅承担极低至中低不透明度（`12% / 17% / 25% / 35%`）的色温定调与可读性衬底；
   - **亮/深双模式同权（Light & Dark Parity）**：亮色冰晶采用纯白微透 `rgba(255, 255, 255, α)`，深色蓝曜采用冷蓝宝石微透 `rgba(22~24, 34~38, 58~66, α)`，严禁在深色模式下退化为死黑实心块。
2. **第 2 层：斯涅尔物理几何折射层（Snell `n=1.5` SDF Lens & `feDisplacementMap`）**
   - **凸面超椭圆截面与中心有限差分法线**：沿倒角宽度 `bezel` 建立凸超椭圆玻璃高度函数 $h(d) = H_c \cdot (1 - (1 - d/b)^p)^{1/p}$，以步长 $\Delta = 10^{-3}$ 计算中心有限差分导数 $f'(x) = \frac{h(x+\Delta) - h(x-\Delta)}{2\Delta}$ 与单位外法线 $\mathbf{n} = \text{normalize}(-f'(x), 1)$；
   - **真实斯涅尔折射定律与 127 点径向查找表（127-LUT）**：按空气折射率 $n_1 = 1.0$ 进入冠牌光学玻璃 $n_2 = 1.5$ 求解折射角 $\theta_2 = \arcsin\left(\frac{n_1}{n_2}\sin\theta_1\right)$ 及局部像素偏折量 $\Delta r = D_{\text{opt}} \cdot \eta(x) \cdot \tan(\theta_1 - \theta_2)$，沿 `[0, bezel]` 预计算 **127 个径向采样点**；
   - **动态最大模长归一化与中心锐利锁死**：基于圆角矩形有向距离场（Rounded-Box SDF）将二维偏折向量按当前最大模长归一化编码至 `R/G` 双通道 PNG Data URI（平坦中心区 `SDF >= bezel` 精确写入 `#808080`，即 `R=128, G=128` 零位移，确保卡片中心文字 **100% 锐利零畸变**），由 `<feDisplacementMap>` 执行逐像素折射采样。
3. **第 3 层：屏幕混合镜面棱边与光泽层（Screen Specular Rim）**
   - **滤镜内表面光泽叠加**：SVG 透镜管线内置亮边光泽贴图并通过 `<feBlend mode="screen">` 与折射图合成；
   - **双极锥形折射棱边（`.lg-conic-rim::before`）**：使用 `padding: 1.25px` 双层 `mask-composite: exclude` 环形遮罩配合 `conic-gradient(from var(--lg-rim-angle, 135deg) at 50% 50%, ...)` 与 `mix-blend-mode: screen`，呈现左上/右下迎光峰值与侧翼微弱虹彩过渡；
   - **零特异性定位保护与顶栏粘性双保险**：宿主默认定位包裹于 `:where(.lg-conic-rim, .lg-sdf-lens, .lg-refract) { position: relative; }`（特异性 `0,0,0`），仅将 `isolation: isolate` 留在常规类选择器，并对 `.lg-sdf-lens.admin-topbar, .admin-topbar.lg-conic-rim` 显式声明 `position: sticky; top: 8px;`，防止样式表级联顺序覆盖管理台顶栏粘性定位；
   - **指针跟随镜面光斑（Pointer-Tracked Specular）**：按高斯衰减模型 $I(x,y) = \alpha \cdot \exp\left(-\frac{(x-p_x)^2 + (y-p_y)^2}{2\sigma^2}\right)$ 由 `requestAnimationFrame` 节流驱动 `radial-gradient` 光斑。
4. **第 4 层：体积厚度内阴影层（Volumetric Inset Box-Shadow）**
   - 组合顶部高光入射（`--lg-spec-top-*`）、腔体柔光漫射（`--lg-spec-vol-*`）、底部暗部回光（`--lg-spec-bot-*`）与外部悬浮海拔阴影（`--lg-elevation-*`），塑造真实的玻璃边缘厚度感。

## 二、四档场景分型矩阵与双模式 Token 基线

### 2.1 四档标准场景分型（`LIQUID_GLASS_ARCHETYPES`）

| 场景分型 ID | 典型承载组件 | 底色不透明度 `α` | 亮色填充 (`:root`) | 深色填充 (`html.dark`) | 折射强度 `scale` | 镜面高光 / 内阴影权重 | 背景模糊 `blur` | 圆角 / 倒角 `bezel` |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| **`button`** (`pill`) | 顶栏胶囊触发器、轻量悬浮控制按钮 | **12%** | `rgba(255, 255, 255, 0.12)` | `rgba(24, 38, 66, 0.12)` | **`s ≈ 110`** (`D=146.5px`) | `0.95` / `0.95` | **`0px`**（全清透折射） | `999px` / `12~16px` |
| **`nav`** (`topbar`) | 管理台粘性顶栏 `.admin-topbar`、驾驶舱头栏 `cockpit-masthead` | **17%** | `rgba(255, 255, 255, 0.17)` | `rgba(22, 34, 58, 0.17)` | **`s ≈ 100`** (`D=133.2px`) | `0.91` / `0.94` | **`2px`**（浅景高透） | `18~24px` / `18~22px` |
| **`card`** (`sheet`) | 驾驶舱 KPI 浮卡、待办处置舱、能力矩阵、事件长河外框 | **25%** | `rgba(255, 255, 255, 0.25)` | `rgba(22, 34, 58, 0.25)` | **`s ≈ 60`** (`D=79.9px`) | `0.50` / `0.50` | **`2px / 14px / 29px`**（浅/标准/深三档） | `22px` / `20~24px` |
| **`panel`** (`cmdk` / `modal`) | `Cmd/Ctrl+K` 全局命令面板、高优模态弹窗与抽屉 | **35%** | `rgba(255, 255, 255, 0.35)` | `rgba(22, 34, 58, 0.35)` | **`s ≈ 70`** (`D=93.2px`) | `0.45` / `0.30` | **`14px`** | `26px` / `24px` |

> **参考模糊阶梯 Token**：`--lg-blur-0: 0px`（清透镜片）、`--lg-blur-nav: 2px`（浅景导航 / `.lg-platter-card--shallow`）、`--lg-blur-soft: 14px`（标准卡片与模态框默认）、`--lg-blur-deep: 29px`（深景重度衬底 / `.lg-platter-card--deep`）。
> **三级历史类名向后兼容映射**：`.lg-tier-1`（对齐 `nav` / `.lg-control-bar`，胶囊变体 `.lg-control-bar--pill` 对应 `button`）、`.lg-tier-2`（对齐 `card` / `.lg-platter-card`）、`.lg-tier-3`（对齐 `panel` / `.lg-dialog-surface` 与 `.lg-drawer-surface`）。

### 2.2 合成层预算与应用边界红线

- **同屏独立合成层预算**：单视口内启用 `backdrop-filter` 的独立合成层（含宿主及 `::before` / `::after` 伪元素）严格控制在 **`<= 12` 个**，确保 1440p 视口滚动稳定 60fps。
- **严禁使用 `backdrop-filter` 的区域**：
  1. **数据表格与虚拟列表行**（`.lg-table-row-solid`、`.el-table__row`、`.el-table-v2__row`、`.virtual-table__row`、`.mobile-record`）：强制 `backdrop-filter: none !important`，统一使用无模糊 `--lg-row-bg` / `--lg-row-hover-bg`；
  2. **行内提示条（`.lg-alert-surface`）**：强制 `backdrop-filter: none !important`，仅保留双极微高光内阴影；
  3. **全屏画布底板**：使用 `--lg-canvas-bg`（Light `#edf2f9` / Dark `#0b0f17`）叠合静态多极环境光 `--lg-canvas-ambient` 与 `--lg-cockpit-aurora`。

### 2.3 动态 SDF 透镜管线与全局单例 SVG 结构

1. **按需动态透镜注册表（`<svg id="lg-sdf-lens-defs">`）**：
   `v-liquid-lens` 指令通过共享 `ResizeObserver` 监听宿主几何尺寸，按 `2px` 步长量化 `(width, height, radius, bezel, scale, preset)` 生成确定性键并引用计数复用 `<filter>`；当最后一个引用元素卸载时自动销毁对应滤镜节点，杜绝 DOM 泄漏：
   ```xml
   <svg id="lg-sdf-lens-defs" class="lg-svg-defs" aria-hidden="true">
     <defs>
       <filter id="lg-sdf-nav-..." x="0%" y="0%" width="100%" height="100%" color-interpolation-filters="sRGB">
         <feImage href="data:image/png;base64,..." x="0" y="0" width="W" height="H" preserveAspectRatio="none" result="dispMap" />
         <feDisplacementMap in="SourceGraphic" in2="dispMap" scale="S" xChannelSelector="R" yChannelSelector="G" result="refracted" />
         <feImage href="data:image/png;base64,..." x="0" y="0" width="W" height="H" preserveAspectRatio="none" result="specRim" />
         <feBlend in="refracted" in2="specRim" mode="screen" />
       </filter>
     </defs>
   </svg>
   ```
2. **全局单例中性光泽桥接（`App.vue` 内 `#lg-refract-rim`）**：
   供旧版兼容桥接类使用的全局唯一静态滤镜采用 `#808080` 中性零位移场与 `<feBlend mode="screen">` 微光泽合成，全仓零噪声滤镜残留：
   ```xml
   <svg class="lg-svg-defs" aria-hidden="true" focusable="false">
     <defs>
       <filter id="lg-refract-rim" x="0%" y="0%" width="100%" height="100%" color-interpolation-filters="sRGB">
         <feFlood flood-color="#808080" flood-opacity="1" result="neutralMap" />
         <feDisplacementMap in="SourceGraphic" in2="neutralMap" scale="0" xChannelSelector="R" yChannelSelector="G" result="refracted" />
         <feFlood flood-color="#ffffff" flood-opacity="0.06" result="rimSheen" />
         <feBlend in="refracted" in2="rimSheen" mode="screen" />
       </filter>
     </defs>
   </svg>
   ```

## 三、生产态零重采样直透与高可读交互约束

生产构建已移除开发期调试实验弹窗，由 `web/src/utils/liquidGlassAutoMount.js` 与 `liquidGlassSdfLens.js` 负责按需双缓冲挂载：

- **SVG 光学零重采样直透与双缓冲**：避免视口尺寸微变与容器重排导致的卡片闪烁或帧率抖动，悬浮/滚动期间严守 `<= 12` 个独立 `backdrop-filter` 合成层预算；
- **下拉菜单与主题适配红线**：隐藏邮箱“更多功能”弹出层、系统版本更新面板及模态弹窗在亮/深双模式下统一遵循对应主题表面 Token（禁止出现纯白硬编码底色与过透不可读浮层）；
- **全站统一滚动条**：实时 SSE 事件流、日志区、抽屉与数据表格统一复用账号列表同款细轨道滚动条样式，保持跨页面视觉一致性。

## 四、字体阶梯、数字对齐与 WCAG AA 可读性门禁

1. **等宽数字强制对齐**：凡展示水位、计数、耗时、时间戳、费率与对比度读数的节点，统一绑定 `.lg-tabular` / `.lg-tabular-nums`（`font-variant-numeric: tabular-nums lining-nums`），消除流式刷新时的水平抖动。
2. **字阶体系**：
   - 浮卡主指标数字：`clamp(1.65rem, 2.1vw, 2.05rem)`，字重 `720`，行高 `1.08`，字距 `-0.02em`；
   - 模块标题（H2/H3）：`15px`（`0.9375rem`），字重 `650`；
   - 正文与列表主文案：`13px`（`0.8125rem`），行高 `1.45`；
   - 辅助元数据与状态胶囊：`12px`（`0.75rem`），禁止出现 `< 11px` 的正文信息。
3. **不同玻璃样式和环境光峰值下的 WCAG AA 对比度要求**
   - **亮色冰晶模式**：主文本 `#090f1d`、正文 `#182538`、次要文本 `#314158` 在画布底色 `#edf2f9` 及青蓝、紫罗兰、青绿三组环境光峰值背景上，经 `12% / 17% / 25% / 35%` 四档玻璃底色 Alpha 合成后，对比度**全数 `>= 4.5:1`**；
   - **深色蓝曜模式**：主文本 `#f8fafc`、正文 `#dce6f5`、次要文本 `#b2c3dc` 在画布底色 `#0b0f17` 及皇家蓝、靛紫、深青三组环境光峰值背景上，经四档蓝曜半透底色合成后，对比度**全数 `>= 4.5:1`**。

## 五、六类公共交互动效原语（全站唯一合法动效集）

全站组件交互统一复用以下 6 类公共原语（对应 `liquid-glass.css` 与 `useLiquidMotion.js`），严禁手写非标 `@keyframes` 或泛用 `transition: all`：

| 序号 | 原语分类 | CSS Token / 类名 | Vue Composable / 指令 | 时长与物理曲线 | 适用场景 |
| --- | --- | --- | --- | --- | --- |
| 1 | **入场/退场** (`enter`) | `.lg-motion-enter` / `Transition name="lg-enter"` | `useLiquidStagger(index)` | 入场 `380ms var(--lg-ease-spring)`，退场 `220ms var(--lg-ease-out)` | 首屏模块编排、告警舱展开、弹窗与光学实验室显隐 |
| 2 | **层级切换** (`morph`) | `.lg-segmented` + `.lg-segmented__thumb` | `useLiquidSegmented(options, activeKey)` | `340ms var(--lg-ease-spring)`，`translate3d` + 宽度弹性插值 | 事件长河过滤胶囊、视图维度切换器 |
| 3 | **即时反馈** (`press`) | `.lg-motion-press` + `.is-sweeping` | `useLiquidPress()` / `v-liquid-specular` | 按下 `110ms` 缩至 `scale(0.978)`，释放 `280ms` 弹簧回弹 | 顶栏胶囊按钮、KPI 浮卡、快捷动作瓷砖 |
| 4 | **状态变化** (`state`) | `.lg-motion-state` + `.lg-pulse-dot` | `liquidStatusClass(severity)` | `420ms var(--lg-ease-smooth)` + `2.8s` 在线呼吸点 | 能力热力矩阵、容量水位条、SSE 连接态势徽章 |
| 5 | **长内容滚动** (`scroll`) | `.lg-scroll-fade`（`data-scroll-top/bottom`） | `useLiquidScrollMask(containerRef)` | 顶/底 `28px` 线性 `mask-image` 渐隐遮罩，`180ms` 切换 | 实时事件长河、待办列表滚动容器 |
| 6 | **实时流落入** (`stream`) | `TransitionGroup name="lg-stream"` + `.lg-stream-fresh` | `useLiquidEventStream(options)` | 顶部液滴落入 `420ms var(--lg-ease-spring)` + `1.2s` 微光消散 | 运营驾驶舱 SSE 实时事件流上屏 |

## 六、跨引擎光学回退与无障碍降级规范

1. **三态渲染引擎自适应（`data-lg-lens-mode`）**：
   - `chromium-sdf`（Chromium 内核默认）：激活 `backdrop-filter: var(--lg-sdf-filter) blur(...) saturate(...) brightness(...)` 完整斯涅尔 SVG 位移折射管线；
   - `optical-fallback`（Safari WebKit / Firefox Gecko 自动识别）：由于非 Chromium 引擎对 `backdrop-filter: url(#svg)` 支持受限，自动切换为多层高饱和光学折射回退（`blur(var(--lg-fallback-blur, 14px)) saturate(176%) brightness(105%)` + 完整 `conic-gradient` 屏幕棱边 + 体积内阴影），零黑块或闪烁；
   - `disabled`：显式关闭位移贴图时仅保留对应分型的基准模糊与体积高光（`pill` 档强制 `backdrop-filter: none !important`）。
2. **`prefers-reduced-motion: reduce`**：自动停用弹簧过冲、微位移、呼吸动画与指针跟随 `requestAnimationFrame` 监听；分段滑块保留精确位移定位而关闭过渡时长。
3. **`prefers-reduced-transparency: reduce` 及不支持 `backdrop-filter` 环境**：自动切换为高对比实心表面（Light `#ffffff` / Dark `#171f2c`）与 `1px solid var(--lg-solid-rim)` 清晰边界，同时停用动态 SVG 透镜生成，确保全场景信息清晰可读。
