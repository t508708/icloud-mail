package httpserver

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"math"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

// Lens displacement/specular maps for the Liquid Glass SDF refraction
// engine (web/src/utils/liquidGlassSdfLens.js).
//
// Why a server endpoint: Chromium executes backdrop-filter: url(#...)
// filters, but feImage refuses to load data: or blob: URLs inside them —
// only real http(s) image URLs load (isolated by device/desktop probes,
// 2026-12-08). The maps are a pure function of the lens geometry, so the
// server generates them on demand and serves them as immutable PNG
// assets. The math below is a faithful port of the JS engine (rounded-box
// SDF + Snell refraction LUT) so the rendered map matches the client-side
// scale computation.

const (
	lensLUTSamples             = 127
	lensFiniteDelta            = 1e-3
	lensScaleMin               = 4.0
	lensScaleMax               = 220.0
	lensMaxMonotonicSlope      = 0.96
	lensFocalMaxMonotonicSlope = 0.78
	lensOuterLandingRatio      = 0.08
	lensIndexAir               = 1.0
	lensSquirclePower          = 2.0
	lensPillowDomeKappa        = 0.86
	lensMaxPixels              = 655_360
	lensCacheEntries           = 1024
	lensCacheMaxBytes          = 64 << 20
	lensPendingLimit           = 64
)

var lensRenderLimit = min(max(runtime.GOMAXPROCS(0), 4), 6)

type lensPreset struct {
	targetScale    float64
	opticalDepthPx float64
}

// Archetype optical parameters from LIQUID_GLASS_ARCHETYPES /
// SDF_LENS_PRESETS in the JS engine (aliases share the archetype values).
var lensPresets = map[string]lensPreset{
	"button":  {targetScale: 38, opticalDepthPx: 50.7},
	"pill":    {targetScale: 38, opticalDepthPx: 50.7},
	"clear":   {targetScale: 38, opticalDepthPx: 50.7},
	"nav":     {targetScale: 64, opticalDepthPx: 85.3},
	"topbar":  {targetScale: 84, opticalDepthPx: 112.0},
	"sidebar": {targetScale: 64, opticalDepthPx: 85.3},
	"card":    {targetScale: 90, opticalDepthPx: 120.0},
	"sheet":   {targetScale: 90, opticalDepthPx: 120.0},
	"subtle":  {targetScale: 90, opticalDepthPx: 120.0},
	"panel":   {targetScale: 84, opticalDepthPx: 112.0},
	"drawer":  {targetScale: 84, opticalDepthPx: 112.0},
	"cmdk":    {targetScale: 84, opticalDepthPx: 112.0},
	"modal":   {targetScale: 84, opticalDepthPx: 112.0},
}

type lensSpec struct {
	kind     byte // 'd' displacement, 's' specular
	preset   string
	width    int
	height   int
	radius   float64
	bezel    float64
	scale    float64
	ior      float64
	specular float64
}

func lensClamp(v, lo, hi float64) float64 {
	return math.Min(hi, math.Max(lo, v))
}

func lensParseFloat(s string) (float64, error) {
	return strconv.ParseFloat(strings.Replace(s, "_", ".", 1), 64)
}

// parseLensMapName parses
// "{d|s}-{preset}-{w}x{h}-r{radius}-b{bezel}-s{scale}-n{ior}-sp{specular}.png"
// and clamps every parameter into the same ranges the JS registry uses.
func parseLensMapName(name string) (lensSpec, bool) {
	var spec lensSpec
	if !strings.HasSuffix(name, ".png") {
		return spec, false
	}
	parts := strings.Split(strings.TrimSuffix(name, ".png"), "-")
	if len(parts) != 8 {
		return spec, false
	}
	if len(parts[0]) != 1 || (parts[0] != "d" && parts[0] != "s") {
		return spec, false
	}
	spec.kind = parts[0][0]
	if _, ok := lensPresets[parts[1]]; !ok {
		return spec, false
	}
	spec.preset = parts[1]
	switch spec.preset {
	case "pill", "clear":
		spec.preset = "button"
	case "sidebar":
		spec.preset = "nav"
	case "sheet", "subtle":
		spec.preset = "card"
	case "cmdk", "modal":
		spec.preset = "panel"
	}
	dims := strings.Split(parts[2], "x")
	if len(dims) != 2 {
		return spec, false
	}
	w, errW := strconv.Atoi(dims[0])
	h, errH := strconv.Atoi(dims[1])
	if errW != nil || errH != nil {
		return spec, false
	}
	spec.width = int(lensClamp(float64(w), 16, 2560))
	spec.height = int(lensClamp(float64(h), 16, 2560))
	if spec.width*spec.height > lensMaxPixels {
		return spec, false
	}
	fields := []struct {
		prefix string
		dst    *float64
	}{
		{"r", &spec.radius},
		{"b", &spec.bezel},
		{"s", &spec.scale},
		{"n", &spec.ior},
		{"sp", &spec.specular},
	}
	for i, f := range fields {
		raw := parts[3+i]
		if !strings.HasPrefix(raw, f.prefix) {
			return spec, false
		}
		v, err := lensParseFloat(strings.TrimPrefix(raw, f.prefix))
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return spec, false
		}
		*f.dst = v
	}
	// Clamp exactly like the JS registry's acquire().
	minDim := math.Min(float64(spec.width), float64(spec.height))
	spec.radius = lensClamp(spec.radius, 0, minDim*0.5)
	maxBezel := math.Max(2, 0.38*math.Max(4, minDim))
	spec.bezel = lensClamp(spec.bezel, math.Min(2, maxBezel), maxBezel)
	spec.scale = lensClamp(math.Abs(spec.scale), lensScaleMin, lensScaleMax)
	spec.ior = lensClamp(spec.ior, 1.1, 2.4)
	spec.specular = lensClamp(spec.specular, 0, 1)
	for _, field := range fields {
		*field.dst = math.Round(*field.dst*100) / 100
		if *field.dst == 0 {
			*field.dst = 0
		}
	}
	return spec, true
}

func lensBezelHeight(d, bezel, squirclePower, crownHeight float64) float64 {
	if d <= 0 {
		return 0
	}
	safeBezel := math.Max(1e-3, bezel)
	if d >= safeBezel {
		return crownHeight
	}
	u := lensClamp(d/safeBezel, 0, 1)
	_ = squirclePower
	// The cubic profile joins the flat center with zero first and second derivatives.
	inv := 1 - u
	return crownHeight * (1 - inv*inv*inv)
}

// lensSnellDisplacement mirrors evaluateSnellRefractionProfile: returns
// the radial displacement in pixels at normalized inward depth u.
func lensSnellDisplacement(u, n1, n2, bezel, opticalDepthPx float64) float64 {
	if u >= 1 {
		return 0
	}
	safeBezel := math.Max(2, bezel)
	crownHeight := safeBezel * 0.72
	heightFn := func(d float64) float64 {
		return lensBezelHeight(d, safeBezel, lensSquirclePower, crownHeight)
	}
	x := lensClamp(u, 0.012, 1) * safeBezel
	derivative := (heightFn(x+lensFiniteDelta) - heightFn(x-lensFiniteDelta)) / (2 * lensFiniteDelta)
	derivative = lensClamp(derivative, 0, 1.75)
	nLen := math.Hypot(-derivative, 1)
	nx := -derivative / nLen
	sinTheta1 := lensClamp(math.Abs(nx), 0, 0.999)
	theta1 := math.Asin(sinTheta1)
	safeN2 := math.Max(1.05, n2)
	theta2 := math.Asin(lensClamp((n1/safeN2)*sinTheta1, 0, 0.999))
	localHeightRatio := 0.78 + 0.22*(heightFn(x)/math.Max(1e-6, crownHeight))
	return math.Max(0, opticalDepthPx*localHeightRatio*math.Tan(theta1-theta2))
}

func lensBuildLUT(spec lensSpec) [lensLUTSamples]float64 {
	var lut [lensLUTSamples]float64
	preset := lensPresets[spec.preset]
	targetScale := spec.scale
	baseOpticalDepth := preset.opticalDepthPx * (targetScale / preset.targetScale)
	rawMax := 0.0
	for i := 0; i < lensLUTSamples; i++ {
		if i == lensLUTSamples-1 {
			lut[i] = 0
			continue
		}
		u := float64(i) / float64(lensLUTSamples-1)
		lut[i] = lensSnellDisplacement(u, lensIndexAir, spec.ior, spec.bezel, baseOpticalDepth)
		if lut[i] > rawMax {
			rawMax = lut[i]
		}
	}
	desiredMax := lensClamp(targetScale, lensScaleMin, lensScaleMax)
	if rawMax > 1e-6 {
		factor := desiredMax / rawMax
		for i := range lut {
			lut[i] *= factor
		}
	}
	// Compress each raw slope smoothly so the source coordinate d + lut(d) increases.
	// Topbar preserves the R3 tangential lip peak at lut[0]; focal surfaces (card/nav/panel/drawer)
	// use a tighter monotonic slope cap plus an outer smoothstep soft-landing envelope so d=0 has
	// exact zero jump (no border step break) and remains strictly monotonic even under clear scaleFactor.
	raw := lut
	lut[lensLUTSamples-1] = 0
	stepPx := math.Max(1e-6, spec.bezel) / float64(lensLUTSamples-1)
	slopeCap := lensFocalMaxMonotonicSlope
	if spec.preset == "topbar" {
		slopeCap = lensMaxMonotonicSlope
	}
	maxStepDelta := slopeCap * stepPx
	for i := lensLUTSamples - 2; i >= 0; i-- {
		rawDelta := raw[i] - raw[i+1]
		if rawDelta <= 0 {
			lut[i] = lut[i+1]
		} else {
			lut[i] = lut[i+1] + maxStepDelta*math.Tanh(rawDelta/maxStepDelta)
		}
	}
	if spec.preset != "topbar" {
		for i := 0; i < lensLUTSamples-1; i++ {
			u := float64(i) / float64(lensLUTSamples-1)
			if u < lensOuterLandingRatio {
				t := lensClamp(u/lensOuterLandingRatio, 0, 1)
				lut[i] *= t * t * (3 - 2*t)
			}
		}
	}
	return lut
}

func lensLUTMax(lut *[lensLUTSamples]float64) float64 {
	peak := 0.0
	for _, v := range lut {
		if v > peak {
			peak = v
		}
	}
	return peak
}

func lensSampleLUT(lut *[lensLUTSamples]float64, u float64) float64 {
	if u >= 1 {
		return 0
	}
	scaled := lensClamp(u, 0, 1) * float64(lensLUTSamples-1)
	i0 := int(math.Min(float64(lensLUTSamples-1), math.Floor(scaled)))
	i1 := int(math.Min(float64(lensLUTSamples-1), float64(i0+1)))
	frac := scaled - float64(i0)
	return lut[i0]*(1-frac) + lut[i1]*frac
}

// lensRoundedBoxSDF mirrors evaluateRoundedBoxSdf.
func lensRoundedBoxSDF(px, py, halfW, halfH, radius float64) (distance, nx, ny float64) {
	r := lensClamp(radius, 0, math.Min(halfW, halfH))
	bx := math.Max(0, halfW-r)
	by := math.Max(0, halfH-r)
	ax := math.Abs(px) - bx
	ay := math.Abs(py) - by
	mx := math.Max(ax, 0)
	my := math.Max(ay, 0)
	outLen := math.Hypot(mx, my)
	distance = outLen + math.Min(math.Max(ax, ay), 0) - r
	sx, sy := 0.0, 0.0
	if px > 0 {
		sx = 1
	} else if px < 0 {
		sx = -1
	}
	if py > 0 {
		sy = 1
	} else if py < 0 {
		sy = -1
	}
	switch {
	case outLen > 1e-6:
		nx = (sx * mx) / outLen
		ny = (sy * my) / outLen
	case ax > ay:
		nx = sx
	case ay > ax:
		ny = sy
	case sx != 0 || sy != 0:
		// JS: inv = 1 / hypot(sx || 1, sy || 1) — a zero sign counts as 1
		// for the length, but the original sign scales the result.
		ex, ey := sx, sy
		if ex == 0 {
			ex = 1
		}
		if ey == 0 {
			ey = 1
		}
		inv := 1 / math.Hypot(ex, ey)
		nx = sx * inv
		ny = sy * inv
	}
	return distance, nx, ny
}

// lensPillowMeniscusNormal bends straight-edge normals smoothly across cards
// so orthogonal horizontal/vertical background gridlines refract into convex
// arcs, while keeping wide low-height banners/bars axially flat (xi=0 -> R=128)
// along their central span to eliminate 8-bit feDisplacementMap vertical bands.
func lensPillowMeniscusNormal(px, py, halfW, halfH, nx, ny, u float64) (mx, my float64) {
	if u >= 1 {
		return nx, ny
	}
	clampedU := lensClamp(u, 0, 1)
	domeWeight := 0.5 * (1 + math.Cos(math.Pi*clampedU))
	safeHalfW := math.Max(1, halfW)
	safeHalfH := math.Max(1, halfH)
	wingX := math.Min(safeHalfW, math.Max(28, safeHalfH*2.15))
	wingY := math.Min(safeHalfH, math.Max(28, safeHalfW*2.15))
	flatHalfW := math.Max(0, safeHalfW-wingX)
	flatHalfH := math.Max(0, safeHalfH-wingY)
	xi := 0.0
	if math.Abs(px) > flatHalfW {
		tx := lensClamp((math.Abs(px)-flatHalfW)/math.Max(1, wingX), 0, 1)
		smoothX := tx * tx * (3 - 2*tx)
		if px < 0 {
			xi = -smoothX
		} else if px > 0 {
			xi = smoothX
		}
	}
	eta := 0.0
	if math.Abs(py) > flatHalfH {
		ty := lensClamp((math.Abs(py)-flatHalfH)/math.Max(1, wingY), 0, 1)
		smoothY := ty * ty * (3 - 2*ty)
		if py < 0 {
			eta = -smoothY
		} else if py > 0 {
			eta = smoothY
		}
	}
	rawX := nx + lensPillowDomeKappa*xi*domeWeight*math.Abs(ny)
	rawY := ny + lensPillowDomeKappa*eta*domeWeight*math.Abs(nx)
	mag := math.Hypot(rawX, rawY)
	if mag <= 1e-6 {
		return nx, ny
	}
	return rawX / mag, rawY / mag
}

// renderLensMapPNG computes the displacement or specular RGBA map and
// encodes it as PNG, mirroring computeRoundedRectSdfPixels.
func renderLensMapPNG(spec lensSpec) ([]byte, error) {
	w, h := spec.width, spec.height
	halfW, halfH := float64(w)*0.5, float64(h)*0.5
	normalRadius := math.Min(math.Min(halfW, halfH), math.Max(spec.radius, spec.bezel))
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	isDisplacement := spec.kind != 's'
	var lut [lensLUTSamples]float64
	safeMax := 1.0
	if isDisplacement {
		lut = lensBuildLUT(spec)
		// Match the frontend feDisplacementMap dynamicScale.
		safeMax = lensLUTMax(&lut)
		if safeMax <= 1e-6 {
			safeMax = 1
		}
	}
	specWidth := lensClamp(spec.bezel*0.42, 5.5, 11.5)
	isTopbar := spec.preset == "topbar"
	isDrawer := spec.preset == "drawer"
	lipH := math.Min(float64(h)*0.48, math.Max(spec.bezel, 26.0))
	for y := 0; y < h && (isDisplacement || spec.specular > 0); y++ {
		yPos := float64(y) + 0.5
		py := yPos - halfH
		for x := 0; x < w; x++ {
			xPos := float64(x) + 0.5
			px := xPos - halfW
			idx := y*w + x
			pIdx := idx * 4
			distance, nx, ny := lensRoundedBoxSDF(px, py, halfW, halfH, spec.radius)
			if normalRadius > spec.radius {
				_, nx, ny = lensRoundedBoxSDF(px, py, halfW, halfH, normalRadius)
			}
			distanceFromSide := -distance
			if isDisplacement {
				var dx, dy float64
				if isTopbar {
					distBottom := float64(h) - yPos
					if distanceFromSide >= -1.5 && distBottom >= 0 && distBottom < lipH {
						uLip := lensClamp(distBottom/math.Max(1e-6, lipH), 0, 1)
						lipEnv := math.Pow(1-uLip, 1.45)
						tLeft := lensClamp(xPos/10.0, 0, 1)
						tRight := lensClamp((float64(w)-xPos)/56.0, 0, 1)
						taper := (tLeft * tLeft * (3 - 2*tLeft)) * (tRight * tRight * (3 - 2*tRight))
						dx = lut[0] * lipEnv * taper
					}
				} else if distanceFromSide < spec.bezel {
					var radialDisp float64
					normU := 0.0
					if distanceFromSide >= 0 {
						normU = distanceFromSide / spec.bezel
						radialDisp = lensSampleLUT(&lut, normU)
					} else {
						radialDisp = lut[0] * math.Exp(-distance/1.8)
					}
					mx, my := lensPillowMeniscusNormal(px, py, halfW, halfH, nx, ny, normU)
					dx = -mx * radialDisp
					dy = -my * radialDisp
					if isDrawer {
						zEnd := spec.bezel * 1.15
						fSpan := math.Max(10.0, spec.bezel*0.65)
						tTop := lensClamp((yPos-zEnd)/fSpan, 0, 1)
						topFade := tTop * tTop * (3 - 2*tTop)
						dx *= topFade
						dy *= topFade
					}
				}
				r, g := 128, 128
				if dx != 0 || dy != 0 {
					r = int(lensClamp(math.Round(128+(dx/safeMax)*127), 0, 255))
					g = int(lensClamp(math.Round(128+(dy/safeMax)*127), 0, 255))
				}
				img.Pix[pIdx] = uint8(r)
				img.Pix[pIdx+1] = uint8(g)
				img.Pix[pIdx+2] = 128
				img.Pix[pIdx+3] = 255
			} else if distanceFromSide >= -1.2 && distanceFromSide <= specWidth {
				lightDot := nx*-0.5 + ny*-0.8660254
				dirFactor := 0.03 + 0.97*math.Pow(math.Max(0, lightDot), 1.50) + 0.36*math.Pow(math.Max(0, -lightDot), 2.15)
				var envelope float64
				if distanceFromSide < 0.8 {
					envelope = math.Max(0, (distanceFromSide+1.2)/2)
				} else {
					envelope = math.Pow(math.Max(0, 1-(distanceFromSide-0.8)/math.Max(1e-6, specWidth-0.8)), 1.75)
				}
				alpha := lensClamp(math.Round(spec.specular*dirFactor*envelope*225), 0, 255)
				if alpha > 0 {
					img.Pix[pIdx] = 255
					img.Pix[pIdx+1] = 255
					img.Pix[pIdx+2] = 255
					img.Pix[pIdx+3] = uint8(alpha)
				}
			}
		}
	}

	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := encoder.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encode lens map: %w", err)
	}
	return buf.Bytes(), nil
}

type lensMapFlight struct {
	done    chan struct{}
	data    []byte
	err     error
	ctx     context.Context
	cancel  context.CancelFunc
	waiters int
}

type lensPNGCache struct {
	sync.Mutex
	entries  map[lensSpec]*list.Element
	lru      list.List
	bytes    int
	inFlight map[lensSpec]*lensMapFlight
	slots    chan struct{}
	render   func(lensSpec) ([]byte, error)
}

type lensPNGEntry struct {
	spec lensSpec
	data []byte
}

// storeLocked charges the entire backing buffer, including unused capacity.
func (cache *lensPNGCache) storeLocked(spec lensSpec, data []byte) {
	if cap(data) > lensCacheMaxBytes {
		return
	}
	if old := cache.entries[spec]; old != nil {
		cache.bytes -= cap(old.Value.(lensPNGEntry).data)
		cache.lru.Remove(old)
		delete(cache.entries, spec)
	}
	for len(cache.entries) >= lensCacheEntries || cache.bytes+cap(data) > lensCacheMaxBytes {
		old := cache.lru.Back()
		entry := old.Value.(lensPNGEntry)
		cache.bytes -= cap(entry.data)
		delete(cache.entries, entry.spec)
		cache.lru.Remove(old)
	}
	cache.entries[spec] = cache.lru.PushFront(lensPNGEntry{spec: spec, data: data})
	cache.bytes += cap(data)
}

func newLensPNGCache(render func(lensSpec) ([]byte, error)) *lensPNGCache {
	return &lensPNGCache{
		entries:  make(map[lensSpec]*list.Element),
		inFlight: make(map[lensSpec]*lensMapFlight),
		slots:    make(chan struct{}, lensRenderLimit),
		render:   render,
	}
}

var (
	errLensRenderBusy = errors.New("lens rendering at capacity")
	lensMapCache      = newLensPNGCache(renderLensMapPNG)
)

func (cache *lensPNGCache) load(ctx context.Context, spec lensSpec) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// lensSpec contains every rendering parameter after clamping and alias
	// normalization, so alternate filename spellings share the same entry.
	cache.Lock()
	if cached, hit := cache.entries[spec]; hit {
		cache.lru.MoveToFront(cached)
		data := cached.Value.(lensPNGEntry).data
		cache.Unlock()
		return data, nil
	}
	flight, hit := cache.inFlight[spec]
	if !hit {
		// A bounded queue accommodates normal cold page loads without allowing
		// arbitrary distinct keys to accumulate pending renders indefinitely.
		if len(cache.inFlight) >= lensPendingLimit {
			cache.Unlock()
			return nil, errLensRenderBusy
		}
		flightCtx, cancel := context.WithCancel(context.Background())
		flight = &lensMapFlight{done: make(chan struct{}), ctx: flightCtx, cancel: cancel}
		cache.inFlight[spec] = flight
		go cache.renderFlight(spec, flight)
	}
	flight.waiters++
	cache.Unlock()
	defer cache.releaseWaiter(spec, flight)
	select {
	case <-flight.done:
		return flight.data, flight.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (cache *lensPNGCache) releaseWaiter(spec lensSpec, flight *lensMapFlight) {
	cache.Lock()
	defer cache.Unlock()
	flight.waiters--
	if flight.waiters == 0 {
		flight.cancel()
		// A new request must not inherit an abandoned flight's cancellation.
		if cache.inFlight[spec] == flight {
			delete(cache.inFlight, spec)
		}
	}
}

func (cache *lensPNGCache) renderFlight(spec lensSpec, flight *lensMapFlight) {
	defer flight.cancel()
	var data []byte
	var err error
	select {
	case cache.slots <- struct{}{}:
		if err = flight.ctx.Err(); err == nil {
			slog.Debug("lens map rendered", "kind", string(spec.kind), "preset", spec.preset, "width", spec.width, "height", spec.height)
			data, err = cache.render(spec)
		}
		<-cache.slots
	case <-flight.ctx.Done():
		err = flight.ctx.Err()
	}
	cache.Lock()
	if err == nil {
		cache.storeLocked(spec, data)
	}
	flight.data, flight.err = data, err
	if cache.inFlight[spec] == flight {
		delete(cache.inFlight, spec)
	}
	close(flight.done)
	cache.Unlock()
}

func (s *Server) serveLensMap(c *gin.Context, name string) {
	spec, ok := parseLensMapName(name)
	if !ok {
		s.pageNotFound(c)
		return
	}
	cached, err := lensMapCache.load(c.Request.Context(), spec)
	if err != nil {
		switch {
		case errors.Is(err, errLensRenderBusy):
			c.Header("Retry-After", "1")
			c.Status(http.StatusServiceUnavailable)
		case c.Request.Context().Err() != nil:
			return
		default:
			c.Status(http.StatusInternalServerError)
		}
		return
	}
	c.Writer.Header().Del("Pragma")
	c.Header("Cache-Control", "public, max-age=31536000, immutable")
	c.Data(http.StatusOK, "image/png", cached)
}
