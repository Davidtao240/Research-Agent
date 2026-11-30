package survey

import (
	"errors"
	"math"
	"strings"
)

const (
	minSEMPaths = 1
	maxSEMPaths = 10
)

var (
	errSEMConstructs = errors.New("结构方程路径模型请定义 2 至 6 个潜变量，每个潜变量包含 2 至 10 个互异的可统计字段。")
	errSEMNames      = errors.New("请为每个潜变量填写不重复的名称（最多 128 个 UTF-8 字节）。")
	errSEMPaths      = errors.New("结构方程路径模型请定义 1 至 10 条互异的有向路径，起止潜变量须已定义且不可相同。")
	errSEMCycle      = errors.New("结构方程路径不能包含环路或自环，请确保路径构成有向无环图（DAG）。")
	errSEMEstimator  = errors.New("SEM 估计方法仅支持 ml_latent_v1（潜在变量极大似然估计）或 composite_path_v1（合成分数路径分析）。")
)

// SEMPathOptions defines one directed structural path from one construct to another.
type SEMPathOptions struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// SEMOptions configures a latent-variable structural equation path model.
type SEMOptions struct {
	Constructs []CFAConstructOptions `json:"constructs"`
	Paths      []SEMPathOptions      `json:"paths"`
	Estimator  string                `json:"estimator,omitempty"`
}

// SEMPathResult holds one estimated standardized structural path coefficient
// (and unstandardized beta when estimated via ML SEM).
type SEMPathResult struct {
	From               string   `json:"from"`
	To                 string   `json:"to"`
	Beta               float64  `json:"beta"`
	UnstandardizedBeta *float64 `json:"unstandardizedBeta,omitempty"`
	StdError           float64  `json:"stdError"`
	TStat              *float64 `json:"tStat,omitempty"`
}

// SEMEndogenousResult summarizes the structural regression / variance explained for one endogenous construct.
type SEMEndogenousResult struct {
	Construct        string   `json:"construct"`
	Predictors       []string `json:"predictors"`
	Included         int      `json:"included"`
	RSquared         *float64 `json:"rSquared,omitempty"`
	AdjustedRSquared *float64 `json:"adjustedRSquared,omitempty"`
}

// SEMFitIndices holds covariance-based goodness-of-fit indices comparing the
// observed indicator correlation matrix S with the model-implied matrix Sigma-hat.
type SEMFitIndices struct {
	ChiSquare float64  `json:"chiSquare"`
	DF        int      `json:"df"`
	PValue    *float64 `json:"pValue,omitempty"`
	CFI       float64  `json:"cfi"`
	TLI       float64  `json:"tli"`
	RMSEA     float64  `json:"rmsea"`
	SRMR      float64  `json:"srmr"`
}

// SEMResult holds measurement model validity and structural path estimation results.
type SEMResult struct {
	Constructs        []CFAConstructResult  `json:"constructs"`
	Paths             []SEMPathResult       `json:"paths"`
	Endogenous        []SEMEndogenousResult `json:"endogenous"`
	CorrelationMatrix [][]float64           `json:"correlationMatrix"`
	DiscriminantValid bool                  `json:"discriminantValid"`
	FitIndices        *SEMFitIndices        `json:"fitIndices,omitempty"`
}

// SEM reports latent path analysis over complete numeric valid rows.
type SEM struct {
	SEMOptions
	MethodVersion     string     `json:"methodVersion,omitempty"`
	MethodLabel       string     `json:"methodLabel,omitempty"`
	Converged         *bool      `json:"converged,omitempty"`
	Iterations        int        `json:"iterations,omitempty"`
	Warnings          []string   `json:"warnings,omitempty"`
	Included          int        `json:"included"`
	Missing           int        `json:"missing"`
	NonNumeric        int        `json:"nonNumeric"`
	Result            *SEMResult `json:"result,omitempty"`
	UnavailableReason string     `json:"unavailableReason,omitempty"`
}

func normalizeSEMEstimator(raw string) (string, string, error) {
	switch strings.TrimSpace(raw) {
	case "", SEMEstimatorCompositePath:
		return SEMEstimatorCompositePath, semLabelCompositePath, nil
	case SEMEstimatorMLLatent:
		return SEMEstimatorMLLatent, semLabelMLLatent, nil
	default:
		return "", "", errSEMEstimator
	}
}

type semEdge struct {
	fromIdx int
	toIdx   int
}

type semAccumulator struct {
	SEM
	allIndices      []int
	constructSlices [][2]int
	edges           []semEdge
	rows            [][]float64
}

func newSEM(options SEMOptions, header []string, byName map[string]int) (*semAccumulator, error) {
	estimator, methodLabel, err := normalizeSEMEstimator(options.Estimator)
	if err != nil {
		return nil, err
	}
	normalized, allIndices, slicesRange, err := normalizeConstructs(
		options.Constructs, "sem.constructs.columns", header, byName, errSEMConstructs, errSEMNames,
	)
	if err != nil {
		return nil, err
	}
	if len(options.Paths) < minSEMPaths || len(options.Paths) > maxSEMPaths {
		return nil, errSEMPaths
	}

	nameToIdx := make(map[string]int, len(normalized))
	for i, c := range normalized {
		nameToIdx[strings.ToLower(c.Name)] = i
	}

	nConstructs := len(normalized)
	edges := make([]semEdge, 0, len(options.Paths))
	normalizedPaths := make([]SEMPathOptions, 0, len(options.Paths))
	seenEdge := make(map[[2]int]bool, len(options.Paths))
	adj := make([][]int, nConstructs)
	inDegree := make([]int, nConstructs)

	for _, p := range options.Paths {
		fromIdx, okFrom := nameToIdx[strings.ToLower(strings.TrimSpace(p.From))]
		toIdx, okTo := nameToIdx[strings.ToLower(strings.TrimSpace(p.To))]
		if !okFrom || !okTo {
			return nil, errSEMPaths
		}
		if fromIdx == toIdx {
			return nil, errSEMCycle
		}
		key := [2]int{fromIdx, toIdx}
		if seenEdge[key] {
			return nil, errSEMPaths
		}
		seenEdge[key] = true
		edges = append(edges, semEdge{fromIdx: fromIdx, toIdx: toIdx})
		normalizedPaths = append(normalizedPaths, SEMPathOptions{
			From: normalized[fromIdx].Name,
			To:   normalized[toIdx].Name,
		})
		adj[fromIdx] = append(adj[fromIdx], toIdx)
		inDegree[toIdx]++
	}

	// Kahn's topological sort to guarantee DAG (acyclic directed graph).
	queue := make([]int, 0, nConstructs)
	for i := range nConstructs {
		if inDegree[i] == 0 {
			queue = append(queue, i)
		}
	}
	visited := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited++
		for _, next := range adj[cur] {
			inDegree[next]--
			if inDegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	if visited != nConstructs {
		return nil, errSEMCycle
	}

	return &semAccumulator{
		SEM: SEM{
			SEMOptions: SEMOptions{
				Constructs: normalized,
				Paths:      normalizedPaths,
				Estimator:  estimator,
			},
			MethodVersion: estimator,
			MethodLabel:   methodLabel,
		},
		allIndices:      allIndices,
		constructSlices: slicesRange,
		edges:           edges,
	}, nil
}

func (a *semAccumulator) add(record []string) {
	for _, idx := range a.allIndices {
		if fieldAt(record, idx) == "" {
			a.Missing++
			return
		}
	}
	vals := make([]float64, len(a.allIndices))
	for i, idx := range a.allIndices {
		v, ok := parseFiniteNumber(fieldAt(record, idx))
		if !ok {
			a.NonNumeric++
			return
		}
		vals[i] = v
	}
	a.Included++
	a.rows = append(a.rows, vals)
}

func (a *semAccumulator) finish() *SEM {
	result := &a.SEM
	if a.Estimator == SEMEstimatorMLLatent {
		mlOut := estimateLatentML(a.Constructs, a.constructSlices, a.edges, a.Paths, a.rows, true)
		if mlOut.unavailable != "" {
			result.UnavailableReason = mlOut.unavailable
			if mlOut.iterations > 0 {
				conv := mlOut.converged
				result.Converged = &conv
				result.Iterations = mlOut.iterations
			}
			result.Warnings = mlOut.warnings
			return result
		}
		conv := mlOut.converged
		result.Converged = &conv
		result.Iterations = mlOut.iterations
		result.Warnings = mlOut.warnings
		result.Result = &SEMResult{
			Constructs:        mlOut.cfaResult.Constructs,
			Paths:             mlOut.semPaths,
			Endogenous:        mlOut.endogenous,
			CorrelationMatrix: mlOut.cfaResult.CorrelationMatrix,
			DiscriminantValid: mlOut.cfaResult.DiscriminantValid,
			FitIndices:        mlOut.fitIndices,
		}
		return result
	}

	measurement, stdScores, unavailable := computeMeasurementModel(a.Constructs, a.constructSlices, a.rows, len(a.allIndices))
	if unavailable != "" {
		result.UnavailableReason = unavailable
		return result
	}

	n := len(stdScores)
	// Group incoming edges by endogenous construct while keeping first-seen order.
	predsByTarget := make(map[int][]int)
	edgeIdxByTarget := make(map[int][]int)
	var targetOrder []int
	for idx, e := range a.edges {
		if _, exists := predsByTarget[e.toIdx]; !exists {
			targetOrder = append(targetOrder, e.toIdx)
		}
		predsByTarget[e.toIdx] = append(predsByTarget[e.toIdx], e.fromIdx)
		edgeIdxByTarget[e.toIdx] = append(edgeIdxByTarget[e.toIdx], idx)
	}

	pathResults := make([]SEMPathResult, len(a.edges))
	endogenousResults := make([]SEMEndogenousResult, 0, len(targetOrder))
	r2ByTarget := make(map[int]float64, len(targetOrder))

	for _, toIdx := range targetOrder {
		predIdxs := predsByTarget[toIdx]
		edgeIdxs := edgeIdxByTarget[toIdx]
		m := len(predIdxs)
		predNames := make([]string, m)
		for j, pIdx := range predIdxs {
			predNames[j] = a.Constructs[pIdx].Name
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
		if reason != "" {
			result.UnavailableReason = reason
			return result
		}

		for j, eIdx := range edgeIdxs {
			coef := fit.Predictors[j]
			pathResults[eIdx] = SEMPathResult{
				From:     a.Paths[eIdx].From,
				To:       a.Paths[eIdx].To,
				Beta:     coef.Coefficient,
				StdError: coef.StdError,
				TStat:    coef.TStat,
			}
		}
		if fit.RSquared != nil {
			r2ByTarget[toIdx] = *fit.RSquared
		}
		endogenousResults = append(endogenousResults, SEMEndogenousResult{
			Construct:        a.Constructs[toIdx].Name,
			Predictors:       predNames,
			Included:         n,
			RSquared:         fit.RSquared,
			AdjustedRSquared: fit.AdjustedRSquared,
		})
	}

	fitIndices := computeSEMFitIndices(a.rows, a.constructSlices, measurement, a.edges, pathResults, r2ByTarget)
	conv := true
	result.Converged = &conv

	result.Result = &SEMResult{
		Constructs:        measurement.Constructs,
		Paths:             pathResults,
		Endogenous:        endogenousResults,
		CorrelationMatrix: measurement.CorrelationMatrix,
		DiscriminantValid: measurement.DiscriminantValid,
		FitIndices:        fitIndices,
	}
	return result
}

func computeSEMFitIndices(
	rows [][]float64,
	constructSlices [][2]int,
	measurement *CFAResult,
	edges []semEdge,
	pathResults []SEMPathResult,
	r2ByTarget map[int]float64,
) *SEMFitIndices {
	n := len(rows)
	k := len(constructSlices)
	if n <= 2 || k < minCFAConstructs || len(rows[0]) < 4 {
		return nil
	}
	p := len(rows[0])

	obsCorr, _, _, ok := pearsonCorrelationMatrix(rows, p)
	if !ok {
		return nil
	}

	// Build loading matrix Lambda (p x k).
	lambda := make([][]float64, p)
	for i := range p {
		lambda[i] = make([]float64, k)
	}
	for cIdx, slice := range constructSlices {
		start, end := slice[0], slice[1]
		for j := 0; j < end-start; j++ {
			lambda[start+j][cIdx] = measurement.Constructs[cIdx].Items[j].Loading
		}
	}

	// Build (I - B) where B[to][from] = beta, and invert it.
	iMinusB := make([][]float64, k)
	for i := range k {
		iMinusB[i] = make([]float64, k)
		iMinusB[i][i] = 1.0
	}
	hasIncoming := make([]bool, k)
	for eIdx, e := range edges {
		iMinusB[e.toIdx][e.fromIdx] -= pathResults[eIdx].Beta
		hasIncoming[e.toIdx] = true
	}
	invIMinusB, ok := invertSquareMatrix(iMinusB)
	if !ok {
		return nil
	}

	// Build latent disturbance covariance matrix Psi (k x k).
	// Exogenous constructs carry their observed standardized correlation block;
	// endogenous constructs carry diagonal disturbance variance max(eps, 1 - R^2).
	const minDiagVar = 1e-4
	psi := make([][]float64, k)
	for i := range k {
		psi[i] = make([]float64, k)
	}
	exogCount := 0
	for i := range k {
		if !hasIncoming[i] {
			exogCount++
			for j := range k {
				if !hasIncoming[j] {
					psi[i][j] = measurement.CorrelationMatrix[i][j]
				}
			}
		} else {
			r2 := max(0.0, min(1.0, r2ByTarget[i]))
			psi[i][i] = max(minDiagVar, 1.0-r2)
		}
	}

	// Model-implied latent covariance: Phi_hat = (I - B)^{-1} Psi (I - B)^{-T}.
	phiHat := matMulTransposeRight(matMul(invIMinusB, psi), invIMinusB)
	// Model-implied indicator covariance: Sigma_hat = Lambda Phi_hat Lambda^T + Theta.
	sigmaHat := matMulTransposeRight(matMul(lambda, phiHat), lambda)
	for i := range p {
		theta := max(minDiagVar, 1.0-sigmaHat[i][i])
		sigmaHat[i][i] += theta
	}
	for i := range p {
		for j := i + 1; j < p; j++ {
			avg := 0.5 * (sigmaHat[i][j] + sigmaHat[j][i])
			sigmaHat[i][j] = avg
			sigmaHat[j][i] = avg
		}
	}

	// Free parameters q = 2p (loadings/variances + error variances) + |paths| + exog*(exog-1)/2.
	moments := p * (p + 1) / 2
	freeParams := 2*p + len(edges) + exogCount*(exogCount-1)/2
	df := moments - freeParams
	if df <= 0 {
		return nil
	}

	_, logDetS, okS := choleskyInvertAndLogDet(obsCorr)
	sigmaInv, logDetSigma, okSigma := choleskyInvertAndLogDet(sigmaHat)
	if !okS || !okSigma {
		return nil
	}

	var trace float64
	for i := range p {
		for j := range p {
			trace += obsCorr[i][j] * sigmaInv[j][i]
		}
	}
	fML := logDetSigma + trace - logDetS - float64(p)
	chiSquare := max(0.0, float64(n-1)*fML)

	// Independence (null) baseline model: Sigma_0 = I_p.
	chiNull := max(0.0, -float64(n-1)*logDetS)
	dfNull := p * (p - 1) / 2
	if dfNull <= 0 {
		return nil
	}

	dModel := max(0.0, chiSquare-float64(df))
	dNull := max(0.0, chiNull-float64(dfNull))
	cfi := 1.0
	if dNull > 0 {
		cfi = max(0.0, min(1.0, 1.0-dModel/dNull))
	}

	rNull := chiNull / float64(dfNull)
	rModel := chiSquare / float64(df)
	tli := 1.0
	if rNull > 1.0 {
		tli = (rNull - rModel) / (rNull - 1.0)
	}

	rmsea := math.Sqrt(max(0.0, (chiSquare-float64(df))/(float64(df)*float64(n-1))))

	var sumSq float64
	for i := range p {
		for j := i; j < p; j++ {
			d := obsCorr[i][j] - sigmaHat[i][j]
			sumSq += d * d
		}
	}
	srmr := math.Sqrt(2.0 * sumSq / float64(p*(p+1)))

	for _, v := range []float64{chiSquare, cfi, tli, rmsea, srmr} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
	}

	pVal := chiSquareUpperTail(chiSquare, df)
	return &SEMFitIndices{
		ChiSquare: chiSquare,
		DF:        df,
		PValue:    &pVal,
		CFI:       cfi,
		TLI:       tli,
		RMSEA:     rmsea,
		SRMR:      srmr,
	}
}

func matMul(a, b [][]float64) [][]float64 {
	rows := len(a)
	inner := len(b)
	cols := len(b[0])
	out := make([][]float64, rows)
	for i := range rows {
		out[i] = make([]float64, cols)
		for k := range inner {
			aik := a[i][k]
			if aik == 0 {
				continue
			}
			for j := range cols {
				out[i][j] += aik * b[k][j]
			}
		}
	}
	return out
}

func matMulTransposeRight(a, b [][]float64) [][]float64 {
	rows := len(a)
	cols := len(b)
	inner := len(a[0])
	out := make([][]float64, rows)
	for i := range rows {
		out[i] = make([]float64, cols)
		for j := range cols {
			var sum float64
			for k := range inner {
				sum += a[i][k] * b[j][k]
			}
			out[i][j] = sum
		}
	}
	return out
}

func invertSquareMatrix(m [][]float64) ([][]float64, bool) {
	n := len(m)
	aug := make([][]float64, n)
	for i := range n {
		aug[i] = make([]float64, 2*n)
		copy(aug[i][:n], m[i])
		aug[i][n+i] = 1.0
	}
	for col := range n {
		pivot := col
		maxVal := math.Abs(aug[col][col])
		for row := col + 1; row < n; row++ {
			if abs := math.Abs(aug[row][col]); abs > maxVal {
				maxVal = abs
				pivot = row
			}
		}
		if maxVal <= 1e-12 || math.IsNaN(maxVal) || math.IsInf(maxVal, 0) {
			return nil, false
		}
		if pivot != col {
			aug[col], aug[pivot] = aug[pivot], aug[col]
		}
		div := aug[col][col]
		for j := range 2 * n {
			aug[col][j] /= div
		}
		for row := range n {
			if row == col {
				continue
			}
			factor := aug[row][col]
			if factor == 0 {
				continue
			}
			for j := range 2 * n {
				aug[row][j] -= factor * aug[col][j]
			}
		}
	}
	inv := make([][]float64, n)
	for i := range n {
		inv[i] = make([]float64, n)
		copy(inv[i], aug[i][n:])
	}
	return inv, true
}
