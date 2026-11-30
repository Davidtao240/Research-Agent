package survey

import (
	"fmt"
	"math"
)

const (
	// CFAEstimatorPCAScreening is the legacy first-principal-component screening estimator.
	CFAEstimatorPCAScreening = "pca_screening_v1"
	// CFAEstimatorMLLatent is the covariance-based Maximum Likelihood latent CFA estimator.
	CFAEstimatorMLLatent = "ml_latent_v1"

	// SEMEstimatorCompositePath is the legacy composite factor score OLS path estimator.
	SEMEstimatorCompositePath = "composite_path_v1"
	// SEMEstimatorMLLatent is the covariance-based Maximum Likelihood latent SEM estimator.
	SEMEstimatorMLLatent = "ml_latent_v1"

	cfaLabelPCAScreening = "主成分筛查（PCA 代理载荷）"
	cfaLabelMLLatent     = "潜在变量极大似然估计（ML CFA）"

	semLabelCompositePath = "合成分数路径分析（PCA+OLS）"
	semLabelMLLatent      = "潜在变量极大似然估计（ML SEM）"

	mlThetaFloor       = 1e-4
	mlHeywoodThreshold = 5e-4
	mlMaxIterations    = 500
	mlGradTol          = 1e-7
	mlLooseGradTol     = 1e-4
)

type mlSpec struct {
	constructs      []CFAConstructOptions
	constructSlices [][2]int
	edges           []semEdge // nil/empty for CFA
	isSEM           bool
	p               int
	k               int
	hasIncoming     []bool
	exogIndices     []int
	exogPos         []int // -1 for endogenous, 0..kExog-1 for exogenous

	// Parameter vector layout:
	// [0, p): loadings lambda_0 .. lambda_{p-1}
	// [p, p+nPaths): structural paths beta_0 .. beta_{nPaths-1} (SEM only)
	// [p+nPaths, p+nPaths+nExogCorr): Cholesky correlation params z for exogenous block (or all k for CFA)
	// [p+nPaths+nExogCorr, q): log-shifted error variances tau_0 .. tau_{p-1}, theta_i = mlThetaFloor + exp(tau_i)
	offPaths int
	offCorr  int
	offTheta int
	q        int
	df       int
}

type mlEstimateOutput struct {
	cfaResult   *CFAResult
	semPaths    []SEMPathResult
	endogenous  []SEMEndogenousResult
	fitIndices  *SEMFitIndices
	converged   *bool
	iterations  int
	warnings    []string
	unavailable string
}

func buildMLSpec(constructs []CFAConstructOptions, constructSlices [][2]int, edges []semEdge, isSEM bool) (*mlSpec, string) {
	k := len(constructSlices)
	p := 0
	for _, sl := range constructSlices {
		m := sl[1] - sl[0]
		if m < 2 {
			return nil, "MODEL_NOT_IDENTIFIED"
		}
		p += m
	}
	if k == 0 || p == 0 {
		return nil, "MODEL_NOT_IDENTIFIED"
	}
	if k == 1 && p < 3 {
		return nil, "MODEL_NOT_IDENTIFIED"
	}

	hasIncoming := make([]bool, k)
	if isSEM {
		for _, e := range edges {
			if e.fromIdx < 0 || e.fromIdx >= k || e.toIdx < 0 || e.toIdx >= k || e.fromIdx == e.toIdx {
				return nil, "MODEL_NOT_IDENTIFIED"
			}
			hasIncoming[e.toIdx] = true
		}
	}

	exogIndices := make([]int, 0, k)
	exogPos := make([]int, k)
	for i := range k {
		exogPos[i] = -1
		if !isSEM || !hasIncoming[i] {
			exogPos[i] = len(exogIndices)
			exogIndices = append(exogIndices, i)
		}
	}

	nPaths := 0
	if isSEM {
		nPaths = len(edges)
	}
	kExog := len(exogIndices)
	nExogCorr := kExog * (kExog - 1) / 2

	moments := p * (p + 1) / 2
	q := 2*p + nPaths + nExogCorr
	df := moments - q
	if df < 0 {
		return nil, "MODEL_NOT_IDENTIFIED"
	}

	// Check for isolated 2-indicator construct in SEM (no incoming, no outgoing, and no free exogenous covariance).
	if isSEM {
		hasOutgoing := make([]bool, k)
		for _, e := range edges {
			hasOutgoing[e.fromIdx] = true
		}
		for c := range k {
			m := constructSlices[c][1] - constructSlices[c][0]
			if m == 2 && !hasIncoming[c] && !hasOutgoing[c] && kExog < 2 {
				return nil, "MODEL_NOT_IDENTIFIED"
			}
		}
	}

	return &mlSpec{
		constructs:      constructs,
		constructSlices: constructSlices,
		edges:           edges,
		isSEM:           isSEM,
		p:               p,
		k:               k,
		hasIncoming:     hasIncoming,
		exogIndices:     exogIndices,
		exogPos:         exogPos,
		offPaths:        p,
		offCorr:         p + nPaths,
		offTheta:        p + nPaths + nExogCorr,
		q:               q,
		df:              df,
	}, ""
}

type mlForwardState struct {
	lambda   [][]float64 // p x k
	invIB    [][]float64 // k x k (identity for CFA)
	psi      [][]float64 // k x k
	lExog    [][]float64 // kExog x kExog lower-triangular Cholesky of exogenous correlation block
	rExog    []float64   // row norms sqrt(1 + sum z^2)
	phi      [][]float64 // k x k = invIB * psi * invIB^T
	theta    []float64   // p unique error variances
	sigma    [][]float64 // p x p = lambda * phi * lambda^T + diag(theta)
	sigmaInv [][]float64
	logDet   float64
	ok       bool
}

func (s *mlSpec) forward(params []float64) mlForwardState {
	p, k := s.p, s.k
	lambda := make([][]float64, p)
	for i := range p {
		lambda[i] = make([]float64, k)
	}
	for cIdx, sl := range s.constructSlices {
		for idx := sl[0]; idx < sl[1]; idx++ {
			lambda[idx][cIdx] = params[idx]
		}
	}

	kExog := len(s.exogIndices)
	lExog := make([][]float64, kExog)
	rExog := make([]float64, kExog)
	for i := range kExog {
		lExog[i] = make([]float64, kExog)
	}
	if kExog > 0 {
		lExog[0][0] = 1.0
		rExog[0] = 1.0
		zPos := s.offCorr
		for i := 1; i < kExog; i++ {
			sumSq := 1.0
			for j := 0; j < i; j++ {
				z := params[zPos+j]
				sumSq += z * z
			}
			ri := math.Sqrt(sumSq)
			rExog[i] = ri
			for j := 0; j < i; j++ {
				lExog[i][j] = params[zPos+j] / ri
			}
			lExog[i][i] = 1.0 / ri
			zPos += i
		}
	}

	psi := make([][]float64, k)
	for i := range k {
		psi[i] = make([]float64, k)
	}
	for i := range kExog {
		ci := s.exogIndices[i]
		for j := i; j < kExog; j++ {
			cj := s.exogIndices[j]
			var dot float64
			for m := 0; m <= i; m++ {
				dot += lExog[i][m] * lExog[j][m]
			}
			psi[ci][cj] = dot
			psi[cj][ci] = dot
		}
	}
	if s.isSEM {
		for c := range k {
			if s.hasIncoming[c] {
				psi[c][c] = 1.0
			}
		}
	}

	var invIB [][]float64
	var phi [][]float64
	if !s.isSEM {
		invIB = make([][]float64, k)
		for i := range k {
			invIB[i] = make([]float64, k)
			invIB[i][i] = 1.0
		}
		phi = psi
	} else {
		iMinusB := make([][]float64, k)
		for i := range k {
			iMinusB[i] = make([]float64, k)
			iMinusB[i][i] = 1.0
		}
		for eIdx, e := range s.edges {
			iMinusB[e.toIdx][e.fromIdx] -= params[s.offPaths+eIdx]
		}
		var ok bool
		invIB, ok = invertSquareMatrix(iMinusB)
		if !ok {
			return mlForwardState{ok: false}
		}
		phi = matMulTransposeRight(matMul(invIB, psi), invIB)
	}

	theta := make([]float64, p)
	for i := range p {
		tau := params[s.offTheta+i]
		if tau > 40 {
			tau = 40
		} else if tau < -40 {
			tau = -40
		}
		theta[i] = mlThetaFloor + math.Exp(tau)
	}

	sigma := matMulTransposeRight(matMul(lambda, phi), lambda)
	for i := range p {
		sigma[i][i] += theta[i]
	}
	for i := range p {
		for j := i + 1; j < p; j++ {
			avg := 0.5 * (sigma[i][j] + sigma[j][i])
			sigma[i][j] = avg
			sigma[j][i] = avg
		}
	}

	sigmaInv, logDet, ok := choleskyInvertAndLogDet(sigma)
	if !ok {
		return mlForwardState{ok: false}
	}

	return mlForwardState{
		lambda:   lambda,
		invIB:    invIB,
		psi:      psi,
		lExog:    lExog,
		rExog:    rExog,
		phi:      phi,
		theta:    theta,
		sigma:    sigma,
		sigmaInv: sigmaInv,
		logDet:   logDet,
		ok:       true,
	}
}

func (s *mlSpec) evalAndGrad(params []float64, obsCorr [][]float64, logDetObs float64) (float64, []float64, bool) {
	st := s.forward(params)
	if !st.ok {
		return math.Inf(1), nil, false
	}
	p, k := s.p, s.k

	// F_ML = log|Sigma| + tr(R * Sigma^{-1}) - log|R| - p
	var trace float64
	for i := range p {
		for j := range p {
			trace += obsCorr[i][j] * st.sigmaInv[j][i]
		}
	}
	fVal := st.logDet + trace - logDetObs - float64(p)
	if math.IsNaN(fVal) || math.IsInf(fVal, 0) {
		return math.Inf(1), nil, false
	}

	// G_Sigma = Sigma^{-1} - Sigma^{-1} * R * Sigma^{-1}
	sigInvR := matMul(st.sigmaInv, obsCorr)
	sigInvRSigInv := matMul(sigInvR, st.sigmaInv)
	gSigma := make([][]float64, p)
	for i := range p {
		gSigma[i] = make([]float64, p)
		for j := range p {
			gSigma[i][j] = st.sigmaInv[i][j] - sigInvRSigInv[i][j]
		}
	}

	grad := make([]float64, s.q)

	// 1. Gradient w.r.t. tau_i: (G_Sigma)_{ii} * exp(tau_i)
	for i := range p {
		tau := params[s.offTheta+i]
		if tau > 40 {
			tau = 40
		} else if tau < -40 {
			tau = -40
		}
		grad[s.offTheta+i] = gSigma[i][i] * math.Exp(tau)
	}

	// 2. Gradient w.r.t. Lambda: G_Lambda = 2 * G_Sigma * Lambda * Phi
	gSigLam := matMul(gSigma, st.lambda) // p x k
	gLam := matMul(gSigLam, st.phi)      // p x k
	for cIdx, sl := range s.constructSlices {
		for idx := sl[0]; idx < sl[1]; idx++ {
			grad[idx] = 2.0 * gLam[idx][cIdx]
		}
	}

	// 3. G_Phi = Lambda^T * G_Sigma * Lambda (k x k)
	gPhi := make([][]float64, k)
	for i := range k {
		gPhi[i] = make([]float64, k)
		for j := range k {
			var sum float64
			for r := range p {
				sum += st.lambda[r][i] * gSigLam[r][j]
			}
			gPhi[i][j] = sum
		}
	}

	// 4. Gradient w.r.t. B (SEM only): G_B = 2 * A^T * G_Phi * Phi
	var gPsi [][]float64
	if !s.isSEM {
		gPsi = gPhi
	} else {
		// A^T * G_Phi
		atGPhi := make([][]float64, k)
		for i := range k {
			atGPhi[i] = make([]float64, k)
			for j := range k {
				var sum float64
				for r := range k {
					sum += st.invIB[r][i] * gPhi[r][j]
				}
				atGPhi[i][j] = sum
			}
		}
		gB := matMul(atGPhi, st.phi)
		for eIdx, e := range s.edges {
			grad[s.offPaths+eIdx] = 2.0 * gB[e.toIdx][e.fromIdx]
		}
		gPsi = matMul(atGPhi, st.invIB)
	}

	// 5. Gradient w.r.t. Cholesky correlation params z for exogenous block
	kExog := len(s.exogIndices)
	if kExog > 1 {
		gPsiExog := make([][]float64, kExog)
		for i := range kExog {
			gPsiExog[i] = make([]float64, kExog)
			ci := s.exogIndices[i]
			for j := range kExog {
				cj := s.exogIndices[j]
				gPsiExog[i][j] = gPsi[ci][cj]
			}
		}
		// G_L = 2 * gPsiExog * L
		gL := matMul(gPsiExog, st.lExog)
		for i := range kExog {
			for j := range kExog {
				gL[i][j] *= 2.0
			}
		}
		zPos := s.offCorr
		for i := 1; i < kExog; i++ {
			var dotRow float64
			for m := 0; m <= i; m++ {
				dotRow += gL[i][m] * st.lExog[i][m]
			}
			ri := st.rExog[i]
			for j := 0; j < i; j++ {
				grad[zPos+j] = (gL[i][j] - dotRow*st.lExog[i][j]) / ri
			}
			zPos += i
		}
	}

	return fVal, grad, true
}

func (s *mlSpec) initParams(rows [][]float64, pcaRes *CFAResult, pcaPaths []SEMPathResult, pcaR2 map[int]float64) []float64 {
	params := make([]float64, s.q)

	// 1. Loadings & error variances from PCA screening warm start
	for cIdx, sl := range s.constructSlices {
		for j := 0; j < sl[1]-sl[0]; j++ {
			idx := sl[0] + j
			l := 0.75
			if pcaRes != nil && cIdx < len(pcaRes.Constructs) && j < len(pcaRes.Constructs[cIdx].Items) {
				l = pcaRes.Constructs[cIdx].Items[j].Loading
			}
			if l > 0.95 {
				l = 0.95
			} else if l < -0.95 {
				l = -0.95
			}
			if math.Abs(l) < 0.2 {
				if l < 0 {
					l = -0.2
				} else {
					l = 0.2
				}
			}
			params[idx] = l
			errVar := max(0.05, 1.0-l*l)
			params[s.offTheta+idx] = math.Log(max(1e-3, errVar-mlThetaFloor))
		}
	}

	// 2. Structural paths (SEM only), scaled for Psi_endo = 1 parameterization
	if s.isSEM {
		endoScale := make([]float64, s.k)
		for c := range s.k {
			endoScale[c] = 1.0
			if s.hasIncoming[c] {
				r2 := 0.0
				if pcaR2 != nil {
					r2 = max(0.0, min(0.85, pcaR2[c]))
				}
				endoScale[c] = 1.0 / math.Sqrt(1.0-r2)
			}
		}
		// Scale endogenous loadings down by 1/endoScale so initial Lambda * Phi * Lambda^T matches
		for cIdx, sl := range s.constructSlices {
			if s.hasIncoming[cIdx] {
				for idx := sl[0]; idx < sl[1]; idx++ {
					params[idx] /= endoScale[cIdx]
				}
			}
		}
		for eIdx, e := range s.edges {
			b := 0.3
			if eIdx < len(pcaPaths) {
				b = max(-0.9, min(0.9, pcaPaths[eIdx].Beta))
			}
			// beta_raw = beta_std * d_to / d_from
			params[s.offPaths+eIdx] = b * endoScale[e.toIdx] / endoScale[e.fromIdx]
		}
	}

	// 3. Exogenous correlation Cholesky params
	kExog := len(s.exogIndices)
	if kExog > 1 && pcaRes != nil && len(pcaRes.CorrelationMatrix) == s.k {
		exogCorr := make([][]float64, kExog)
		for i := range kExog {
			exogCorr[i] = make([]float64, kExog)
			ci := s.exogIndices[i]
			for j := range kExog {
				cj := s.exogIndices[j]
				if i == j {
					exogCorr[i][j] = 1.0
				} else {
					// Shrink slightly toward identity for guaranteed SPD warm start
					exogCorr[i][j] = 0.9 * max(-0.95, min(0.95, pcaRes.CorrelationMatrix[ci][cj]))
				}
			}
		}
		if lMat, ok := choleskyLower(exogCorr); ok {
			zPos := s.offCorr
			for i := 1; i < kExog; i++ {
				if lMat[i][i] > 1e-6 {
					for j := 0; j < i; j++ {
						params[zPos+j] = lMat[i][j] / lMat[i][i]
					}
				}
				zPos += i
			}
		}
	}

	return params
}

func choleskyLower(a [][]float64) ([][]float64, bool) {
	p := len(a)
	l := make([][]float64, p)
	for i := range p {
		l[i] = make([]float64, p)
		for j := 0; j <= i; j++ {
			sum := a[i][j]
			for k := 0; k < j; k++ {
				sum -= l[i][k] * l[j][k]
			}
			if i == j {
				if sum <= 1e-12 || math.IsNaN(sum) || math.IsInf(sum, 0) {
					return nil, false
				}
				l[i][j] = math.Sqrt(sum)
			} else {
				l[i][j] = sum / l[j][j]
			}
		}
	}
	return l, true
}

func bfgsOptimize(spec *mlSpec, x0 []float64, obsCorr [][]float64, logDetObs float64) (x []float64, fVal float64, gradNorm float64, iters int, converged bool) {
	n := len(x0)
	x = make([]float64, n)
	copy(x, x0)

	h := make([][]float64, n)
	for i := range n {
		h[i] = make([]float64, n)
		h[i][i] = 1.0
	}

	f, g, ok := spec.evalAndGrad(x, obsCorr, logDetObs)
	if !ok {
		return x, math.Inf(1), math.Inf(1), 0, false
	}

	vecInfNorm := func(v []float64) float64 {
		var m float64
		for _, val := range v {
			if a := math.Abs(val); a > m {
				m = a
			}
		}
		return m
	}
	dot := func(a, b []float64) float64 {
		var s float64
		for i := range a {
			s += a[i] * b[i]
		}
		return s
	}

	for it := 1; it <= mlMaxIterations; it++ {
		gn := vecInfNorm(g)
		if gn < mlGradTol {
			return x, f, gn, it - 1, true
		}

		// Search direction d = -H * g
		d := make([]float64, n)
		for i := range n {
			var sum float64
			for j := range n {
				sum += h[i][j] * g[j]
			}
			d[i] = -sum
		}
		gd := dot(g, d)
		if gd >= 0 || math.IsNaN(gd) || math.IsInf(gd, 0) {
			// Reset inverse Hessian to identity
			for i := range n {
				for j := range n {
					h[i][j] = 0
				}
				h[i][i] = 1.0
				d[i] = -g[i]
			}
			gd = dot(g, d)
		}

		// Backtracking Armijo line search
		alpha := 1.0
		const c1 = 1e-4
		xNew := make([]float64, n)
		var fNew float64
		var gNew []float64
		stepFound := false
		for range 45 {
			for i := range n {
				xNew[i] = x[i] + alpha*d[i]
			}
			ft, gt, okTry := spec.evalAndGrad(xNew, obsCorr, logDetObs)
			if okTry && ft <= f+c1*alpha*gd {
				fNew = ft
				gNew = gt
				stepFound = true
				break
			}
			alpha *= 0.5
		}
		if !stepFound {
			// If gradient is already small enough, treat as converged
			return x, f, gn, it, gn < mlLooseGradTol
		}

		sVec := make([]float64, n)
		yVec := make([]float64, n)
		for i := range n {
			sVec[i] = xNew[i] - x[i]
			yVec[i] = gNew[i] - g[i]
		}
		stepInf := vecInfNorm(sVec)
		relChange := math.Abs(f-fNew) / max(1.0, math.Abs(f))
		gnNew := vecInfNorm(gNew)

		// BFGS update of inverse Hessian H
		ys := dot(yVec, sVec)
		ss := dot(sVec, sVec)
		yy := dot(yVec, yVec)
		if ys > 1e-12*math.Sqrt(ss*yy) && ys > 0 {
			rho := 1.0 / ys
			// hy = H * y
			hy := make([]float64, n)
			for i := range n {
				var sum float64
				for j := range n {
					sum += h[i][j] * yVec[j]
				}
				hy[i] = sum
			}
			yHy := dot(yVec, hy)
			coeff := (1.0 + rho*yHy) * rho
			for i := range n {
				for j := range n {
					h[i][j] += coeff*sVec[i]*sVec[j] - rho*(hy[i]*sVec[j]+sVec[i]*hy[j])
				}
			}
		}

		x, f, g = xNew, fNew, gNew
		if gnNew < mlGradTol || (stepInf < 1e-10 && relChange < 1e-12 && gnNew < 1e-5) {
			return x, f, gnNew, it, true
		}
	}

	gn := vecInfNorm(g)
	return x, f, gn, mlMaxIterations, gn < mlLooseGradTol
}

// estimateLatentML runs covariance-based Maximum Likelihood estimation for CFA (isSEM=false)
// or SEM (isSEM=true).
func estimateLatentML(
	constructs []CFAConstructOptions,
	constructSlices [][2]int,
	edges []semEdge,
	paths []SEMPathOptions,
	rows [][]float64,
	isSEM bool,
) mlEstimateOutput {
	spec, idReason := buildMLSpec(constructs, constructSlices, edges, isSEM)
	if idReason != "" {
		return mlEstimateOutput{unavailable: idReason}
	}

	n := len(rows)
	if n < max(5, spec.p+2) {
		return mlEstimateOutput{unavailable: "INSUFFICIENT_ROWS"}
	}

	obsCorr, _, stds, ok := pearsonCorrelationMatrix(rows, spec.p)
	if !ok {
		return mlEstimateOutput{unavailable: "CONSTANT_COLUMN"}
	}
	_, logDetObs, okPD := choleskyInvertAndLogDet(obsCorr)
	if !okPD {
		return mlEstimateOutput{unavailable: "SINGULAR_COVARIANCE_MATRIX"}
	}

	// Warm start from PCA screening (+ OLS paths for SEM)
	pcaRes, stdScores, _ := computeMeasurementModel(constructs, constructSlices, rows, spec.p)
	var pcaPaths []SEMPathResult
	var pcaR2 map[int]float64
	if isSEM && pcaRes != nil && stdScores != nil {
		pcaPaths, pcaR2 = quickOLSPaths(constructs, edges, paths, stdScores)
	}

	x0 := spec.initParams(rows, pcaRes, pcaPaths, pcaR2)
	xOpt, fML, gradNorm, iters, converged := bfgsOptimize(spec, x0, obsCorr, logDetObs)
	st := spec.forward(xOpt)
	if !st.ok || math.IsNaN(fML) || math.IsInf(fML, 0) {
		converged = false
		return mlEstimateOutput{
			converged:   &converged,
			iterations:  iters,
			unavailable: "NON_CONVERGENT",
		}
	}

	var warnings []string
	if !converged {
		warnings = append(warnings, fmt.Sprintf("极大似然优化在 %d 次迭代后未完全收敛（最大梯度 %.2e），请谨慎解读参数估计。", iters, gradNorm))
	}

	// Detect Heywood cases (error variance hitting lower floor)
	heywoodItems := 0
	for i := range spec.p {
		if st.theta[i] <= mlHeywoodThreshold {
			heywoodItems++
		}
	}
	if heywoodItems > 0 {
		warnings = append(warnings, fmt.Sprintf("检测到 %d 个观测题项的误差方差触及下界（Heywood 案例），已施加正定下界约束以保持协方差矩阵有效。", heywoodItems))
	}

	// Compute latent SDs d_c = sqrt(Phi_cc)
	dLat := make([]float64, spec.k)
	for c := range spec.k {
		dLat[c] = math.Sqrt(max(1e-12, st.phi[c][c]))
	}
	obsSigmaSD := make([]float64, spec.p)
	for i := range spec.p {
		obsSigmaSD[i] = math.Sqrt(max(1e-12, st.sigma[i][i]))
	}

	// Canonicalize latent construct signs so sum of standardized loadings per construct >= 0
	signs := make([]float64, spec.k)
	for cIdx, sl := range spec.constructSlices {
		var sumLoad float64
		for idx := sl[0]; idx < sl[1]; idx++ {
			sumLoad += st.lambda[idx][cIdx] * dLat[cIdx] / obsSigmaSD[idx]
		}
		if sumLoad < 0 {
			signs[cIdx] = -1.0
		} else {
			signs[cIdx] = 1.0
		}
	}

	// A stationary optimum can still have locally unidentified parameters.
	paramCov := computeFisherCovariance(spec, xOpt, st, n)
	if paramCov == nil {
		return mlEstimateOutput{
			converged:   &converged,
			iterations:  iters,
			warnings:    warnings,
			unavailable: "LOCAL_IDENTIFICATION_FAILED",
		}
	}

	// Helper for delta-method SE of any scalar function g(params)
	deltaSE := func(fn func(p []float64) float64) (float64, bool) {
		const eps = 1e-6
		gVec := make([]float64, spec.q)
		pTmp := make([]float64, spec.q)
		copy(pTmp, xOpt)
		for i := range spec.q {
			orig := pTmp[i]
			pTmp[i] = orig + eps
			fp := fn(pTmp)
			pTmp[i] = orig - eps
			fm := fn(pTmp)
			pTmp[i] = orig
			gVec[i] = (fp - fm) / (2 * eps)
		}
		var variance float64
		for i := range spec.q {
			if gVec[i] == 0 {
				continue
			}
			var rowDot float64
			for j := range spec.q {
				rowDot += paramCov[i][j] * gVec[j]
			}
			variance += gVec[i] * rowDot
		}
		if variance <= 0 || math.IsNaN(variance) || math.IsInf(variance, 0) {
			return 0, false
		}
		return math.Sqrt(variance), true
	}

	// Standardized latent correlation matrix
	corrMat := make([][]float64, spec.k)
	for i := range spec.k {
		corrMat[i] = make([]float64, spec.k)
		for j := range spec.k {
			if i == j {
				corrMat[i][j] = 1.0
			} else {
				r := signs[i] * signs[j] * st.phi[i][j] / (dLat[i] * dLat[j])
				corrMat[i][j] = max(-1.0, min(1.0, r))
			}
		}
	}

	// Build construct results (standardized & unstandardized loadings, error variances, CR, AVE)
	constructResults := make([]CFAConstructResult, spec.k)
	markerScale := make([]float64, spec.k)
	for cIdx, sl := range spec.constructSlices {
		m := sl[1] - sl[0]
		items := make([]CFAItemResult, m)
		markerIdx := sl[0]
		alphaC := signs[cIdx] * st.lambda[markerIdx][cIdx] * stds[markerIdx]
		markerScale[cIdx] = alphaC

		var sumLoadings, sumLoadingsSq, sumErrorVar float64
		for j := range m {
			idx := sl[0] + j
			stdLoad := signs[cIdx] * st.lambda[idx][cIdx] * dLat[cIdx] / obsSigmaSD[idx]
			stdErrVar := st.theta[idx] / (obsSigmaSD[idx] * obsSigmaSD[idx])

			var unstdLoad float64
			if math.Abs(alphaC) > 1e-12 {
				unstdLoad = (signs[cIdx] * st.lambda[idx][cIdx] * stds[idx]) / alphaC
			} else {
				unstdLoad = stdLoad * stds[idx]
			}
			unstdCopy := unstdLoad
			errVarCopy := stdErrVar

			itemRes := CFAItemResult{
				Column:                constructs[cIdx].Columns[j],
				Loading:               stdLoad,
				UnstandardizedLoading: &unstdCopy,
				ErrorVariance:         &errVarCopy,
			}
			// Delta-method SE of standardized loading
			cCapture, idxCapture := cIdx, idx
			if se, okSE := deltaSE(func(p []float64) float64 {
				stp := spec.forward(p)
				if !stp.ok {
					return stdLoad
				}
				dc := math.Sqrt(max(1e-12, stp.phi[cCapture][cCapture]))
				sc := math.Sqrt(max(1e-12, stp.sigma[idxCapture][idxCapture]))
				return signs[cCapture] * stp.lambda[idxCapture][cCapture] * dc / sc
			}); okSE {
				seCopy := se
				itemRes.StdError = &seCopy
			}

			items[j] = itemRes
			sumLoadings += stdLoad
			sumLoadingsSq += stdLoad * stdLoad
			sumErrorVar += max(0.0, stdErrVar)
		}

		ave := sumLoadingsSq / float64(m)
		sqrtAve := math.Sqrt(max(0.0, ave))
		var cr float64
		num := sumLoadings * sumLoadings
		if num+sumErrorVar > 0 {
			cr = num / (num + sumErrorVar)
		}

		constructResults[cIdx] = CFAConstructResult{
			Name:            constructs[cIdx].Name,
			Items:           items,
			CR:              cr,
			AVE:             ave,
			SqrtAVE:         sqrtAve,
			ConvergentValid: cr >= 0.7 && ave >= 0.5,
		}
	}

	allDiscriminant := true
	for i := range spec.k {
		var maxAbs float64
		for j := range spec.k {
			if i == j {
				continue
			}
			if a := math.Abs(corrMat[i][j]); a > maxAbs {
				maxAbs = a
			}
		}
		constructResults[i].MaxInterConstructAbsCorr = maxAbs
		constructResults[i].DiscriminantValid = constructResults[i].SqrtAVE > maxAbs
		if !constructResults[i].DiscriminantValid {
			allDiscriminant = false
		}
	}

	// Fit indices
	fitIndices := computeCovarianceFitIndices(obsCorr, logDetObs, st.sigma, fML, n, spec.df)

	cfaRes := &CFAResult{
		Constructs:        constructResults,
		CorrelationMatrix: corrMat,
		DiscriminantValid: allDiscriminant,
		FitIndices:        fitIndices,
	}

	out := mlEstimateOutput{
		cfaResult:  cfaRes,
		fitIndices: fitIndices,
		converged:  &converged,
		iterations: iters,
		warnings:   warnings,
	}

	if isSEM {
		pathResults := make([]SEMPathResult, len(edges))
		for eIdx, e := range edges {
			betaRaw := xOpt[spec.offPaths+eIdx]
			betaStd := signs[e.toIdx] * signs[e.fromIdx] * betaRaw * dLat[e.fromIdx] / dLat[e.toIdx]
			var betaUnstd float64
			if math.Abs(markerScale[e.fromIdx]) > 1e-12 {
				betaUnstd = signs[e.toIdx] * signs[e.fromIdx] * betaRaw * markerScale[e.toIdx] / markerScale[e.fromIdx]
			} else {
				betaUnstd = betaStd
			}
			unstdCopy := betaUnstd

			eCapture, fromCap, toCap := eIdx, e.fromIdx, e.toIdx
			se, okSE := deltaSE(func(p []float64) float64 {
				stp := spec.forward(p)
				if !stp.ok {
					return betaStd
				}
				dfFrom := math.Sqrt(max(1e-12, stp.phi[fromCap][fromCap]))
				dfTo := math.Sqrt(max(1e-12, stp.phi[toCap][toCap]))
				return signs[toCap] * signs[fromCap] * p[spec.offPaths+eCapture] * dfFrom / dfTo
			})
			var tStat *float64
			if okSE && se > 1e-12 {
				z := betaStd / se
				if !math.IsNaN(z) && !math.IsInf(z, 0) {
					tStat = &z
				}
			}

			pathResults[eIdx] = SEMPathResult{
				From:               paths[eIdx].From,
				To:                 paths[eIdx].To,
				Beta:               betaStd,
				UnstandardizedBeta: &unstdCopy,
				StdError:           se,
				TStat:              tStat,
			}
		}

		// Endogenous R² = 1 - Psi_cc / Phi_cc
		predsByTarget := make(map[int][]string)
		var targetOrder []int
		for eIdx, e := range edges {
			if _, ok := predsByTarget[e.toIdx]; !ok {
				targetOrder = append(targetOrder, e.toIdx)
			}
			predsByTarget[e.toIdx] = append(predsByTarget[e.toIdx], paths[eIdx].From)
		}
		endogenous := make([]SEMEndogenousResult, 0, len(targetOrder))
		for _, toIdx := range targetOrder {
			r2 := max(0.0, min(1.0, 1.0-st.psi[toIdx][toIdx]/max(1e-12, st.phi[toIdx][toIdx])))
			r2Copy := r2
			endogenous = append(endogenous, SEMEndogenousResult{
				Construct:  constructs[toIdx].Name,
				Predictors: predsByTarget[toIdx],
				Included:   n,
				RSquared:   &r2Copy,
			})
		}

		out.semPaths = pathResults
		out.endogenous = endogenous
	}

	return out
}

// computeFisherCovariance returns nil when the fitted covariance Jacobian lacks
// numerical full rank, making ordinary Fisher standard errors unreliable.
func computeFisherCovariance(spec *mlSpec, xOpt []float64, st mlForwardState, n int) [][]float64 {
	q := spec.q
	p := spec.p
	const eps = 1e-6

	// Compute M_a = Sigma^{-1} * (dSigma / dtheta_a) for a = 0..q-1
	mList := make([][][]float64, q)
	pTmp := make([]float64, q)
	copy(pTmp, xOpt)
	for a := range q {
		orig := pTmp[a]
		pTmp[a] = orig + eps
		stp := spec.forward(pTmp)
		pTmp[a] = orig - eps
		stm := spec.forward(pTmp)
		pTmp[a] = orig
		if !stp.ok || !stm.ok {
			return nil
		}
		dSig := make([][]float64, p)
		for i := range p {
			dSig[i] = make([]float64, p)
			for j := range p {
				dSig[i][j] = (stp.sigma[i][j] - stm.sigma[i][j]) / (2 * eps)
			}
		}
		mList[a] = matMul(st.sigmaInv, dSig)
	}

	// Fisher Information Matrix I_{ab} = 0.5 * tr(M_a * M_b)
	info := make([][]float64, q)
	for a := range q {
		info[a] = make([]float64, q)
	}
	for a := range q {
		for b := a; b < q; b++ {
			var tr float64
			for i := range p {
				for j := range p {
					tr += mList[a][i][j] * mList[b][j][i]
				}
			}
			val := 0.5 * tr
			info[a][b] = val
			info[b][a] = val
		}
	}

	invInfo, _, ok := choleskyInvertAndLogDet(info)
	if !ok {
		return nil
	}

	// Cholesky can succeed for a numerically rank-deficient Fisher matrix.
	// Bound its condition number in the fitted parameterization, using the
	// induced infinity norm. Fisher is a Gram matrix, so a reciprocal
	// condition below 1e-10 corresponds to loss of precision in the derivatives.
	const minReciprocalCondition = 1e-10
	condition := matrixInfNorm(info) * matrixInfNorm(invInfo)
	if !(condition <= 1/minReciprocalCondition) {
		return nil
	}

	scale := 1.0 / float64(n-1)
	for i := range q {
		for j := range q {
			invInfo[i][j] *= scale
		}
	}
	return invInfo
}

func matrixInfNorm(matrix [][]float64) float64 {
	var norm float64
	for _, row := range matrix {
		var sum float64
		for _, x := range row {
			sum += math.Abs(x)
		}
		norm = max(norm, sum)
	}
	return norm
}

func computeCovarianceFitIndices(obsCorr [][]float64, logDetObs float64, sigmaHat [][]float64, fML float64, n, df int) *SEMFitIndices {
	p := len(obsCorr)
	chiSquare := max(0.0, float64(n-1)*fML)
	var sumSq float64
	for i := range p {
		for j := i; j < p; j++ {
			d := obsCorr[i][j] - sigmaHat[i][j]
			sumSq += d * d
		}
	}
	srmr := math.Sqrt(2.0 * sumSq / float64(p*(p+1)))
	if math.IsNaN(chiSquare) || math.IsInf(chiSquare, 0) || math.IsNaN(srmr) || math.IsInf(srmr, 0) {
		return nil
	}

	fit := &SEMFitIndices{ChiSquare: chiSquare, DF: df, SRMR: srmr}
	if df <= 0 {
		return fit
	}

	pVal := chiSquareUpperTail(chiSquare, df)
	fit.PValue = &pVal
	modelExcess := chiSquare - float64(df)
	rmsea := math.Sqrt(max(0.0, modelExcess/float64(df)/float64(n-1)))
	fit.RMSEA = &rmsea

	// The independence model has Sigma_0 = I. Treat numerically zero excess
	// discrepancy as zero before dividing, especially when TLI's baseline is weak.
	dfNull := float64(p * (p - 1) / 2)
	nullExcess := max(0.0, -float64(n-1)*logDetObs) - dfNull
	const excessTolerance = 1e-10
	if math.Abs(nullExcess) <= excessTolerance*dfNull {
		nullExcess = 0
	}
	dModel := max(0.0, modelExcess)
	if denominator := max(dModel, nullExcess); denominator > excessTolerance {
		cfi := 1 - dModel/denominator
		fit.CFI = &cfi
	}
	if dfNull > 0 && nullExcess > 0 {
		tli := 1 - (modelExcess/float64(df))/(nullExcess/dfNull)
		if !math.IsNaN(tli) && !math.IsInf(tli, 0) {
			fit.TLI = &tli
		}
	}
	return fit
}

func quickOLSPaths(constructs []CFAConstructOptions, edges []semEdge, paths []SEMPathOptions, stdScores [][]float64) ([]SEMPathResult, map[int]float64) {
	n := len(stdScores)
	predsByTarget := make(map[int][]int)
	edgeIdxByTarget := make(map[int][]int)
	for idx, e := range edges {
		predsByTarget[e.toIdx] = append(predsByTarget[e.toIdx], e.fromIdx)
		edgeIdxByTarget[e.toIdx] = append(edgeIdxByTarget[e.toIdx], idx)
	}
	pathResults := make([]SEMPathResult, len(edges))
	r2ByTarget := make(map[int]float64)
	for toIdx, predIdxs := range predsByTarget {
		edgeIdxs := edgeIdxByTarget[toIdx]
		m := len(predIdxs)
		predNames := make([]string, m)
		for j, pIdx := range predIdxs {
			predNames[j] = constructs[pIdx].Name
		}
		xRows := make([][]float64, n)
		yVals := make([]float64, n)
		for i := range n {
			row := make([]float64, m)
			for j, pIdx := range predIdxs {
				row[j] = stdScores[i][pIdx]
			}
			xRows[i] = row
			yVals[i] = stdScores[i][toIdx]
		}
		fit, reason := fitLinearRegression(xRows, yVals, nil, predNames)
		if reason != "" || fit == nil {
			continue
		}
		for j, eIdx := range edgeIdxs {
			pathResults[eIdx] = SEMPathResult{
				From: paths[eIdx].From,
				To:   paths[eIdx].To,
				Beta: fit.Predictors[j].Coefficient,
			}
		}
		if fit.RSquared != nil {
			r2ByTarget[toIdx] = *fit.RSquared
		}
	}
	return pathResults, r2ByTarget
}
