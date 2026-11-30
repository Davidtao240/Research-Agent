package survey

import (
	"encoding/json"
	"math"
	"math/bits"
	"strings"
	"testing"
)

const mlBenchmarkCSV = `x1,x2,x3,m1,m2,m3,y1,y2,y3
3.9158,2.1553,1.9470,1.0876,3.2958,2.5346,2.2582,3.5664,2.2187
1.5961,1.8448,2.0110,1.7502,1.4636,2.9830,3.5752,1.9985,1.7122
1.3033,1.5617,1.2419,1.3036,1.4378,1.7492,1.1612,2.7302,0.7917
2.4383,3.1456,3.0217,2.8459,3.2837,2.3762,2.3610,2.0327,3.0197
2.9371,1.6973,2.8946,1.2554,2.6093,2.3412,2.6142,0.7097,3.1151
3.2518,3.3542,3.0329,3.1665,3.5186,2.6731,3.3935,3.9931,2.3106
3.5165,3.2255,4.5278,1.8009,2.4725,2.4429,2.9532,3.0893,2.8999
3.6852,2.0972,3.8774,4.1203,3.6898,4.1175,3.9549,3.2310,2.3857
1.9863,2.8313,2.7238,3.3204,3.9302,1.9384,2.9391,3.6299,3.6909
3.1295,2.2128,3.1724,3.0955,3.4897,3.0252,3.9574,4.0854,3.4499
2.2038,3.0010,3.3977,2.5091,1.1845,2.1621,2.0437,2.7526,2.1011
2.5572,2.1220,2.3226,3.3895,2.4363,3.9333,2.1046,2.7448,2.7692
5.1529,4.3057,4.2214,3.2172,3.8253,4.4904,4.1429,4.2213,5.0366
2.5774,3.3155,2.9110,3.7799,3.8521,3.3115,2.6679,3.1817,4.3486
2.5408,2.9157,1.9166,2.4770,2.6153,1.4003,2.8700,2.9682,4.1993
4.0936,3.4103,3.3125,5.0190,5.4900,5.2185,4.5894,5.5878,4.4364
2.3390,1.6422,1.4573,2.4207,3.6552,3.8371,1.9495,1.4597,3.3067
1.4387,2.3648,1.3254,2.3243,3.1300,2.6865,2.5416,3.6038,3.7853
3.8005,3.5502,3.6847,3.6294,2.4651,3.6716,3.3114,4.3937,3.4996
2.4878,2.8900,2.5099,3.0829,2.7181,2.1064,2.2068,2.8917,4.5163
2.9156,2.3589,4.2604,2.8548,4.5144,2.9035,3.4251,3.9611,4.1064
5.1624,4.7679,4.2999,4.6849,4.1197,4.3846,3.4633,3.1828,3.4065
3.6543,5.4440,4.0456,3.9092,3.4848,4.0118,4.0023,4.3065,4.2068
0.6010,1.4020,2.2581,3.0959,2.6607,2.9691,1.9203,2.0744,1.8648
2.1883,2.2926,2.7458,1.8851,1.3083,2.6736,3.2080,0.8749,2.4081
1.9490,2.3677,2.4364,4.2153,3.1915,3.1043,3.5790,3.8630,3.3916
2.9267,4.4790,3.4197,3.0527,3.2971,3.0920,2.5851,3.1741,2.9496
2.4163,3.3396,2.1560,2.0796,0.6644,2.7569,1.6597,1.2933,1.7873
1.8866,0.6848,1.4594,1.1334,0.8867,1.4038,2.3935,1.1337,1.4270
3.5824,3.8715,3.8072,3.2889,2.8810,5.1623,2.4561,4.1777,3.3304
3.4161,3.8642,3.8567,2.8506,3.5960,2.9589,3.3202,3.5436,3.0442
3.4792,3.5530,3.9465,3.9658,3.3836,4.2602,2.8150,3.5623,3.3536
-0.1612,0.8084,0.2854,1.5931,2.1366,1.4333,0.2939,0.8330,0.8792
2.8675,3.9091,1.4144,2.1693,3.7658,2.6702,2.8089,2.0975,3.3569
2.8716,2.9736,2.8637,3.3495,2.4945,2.3223,2.7357,3.6081,3.5059
2.0420,3.1305,3.3224,3.0049,3.7373,3.4232,3.8723,3.0007,3.1920
1.7447,2.5670,2.6173,2.5535,2.2331,2.6197,3.1794,1.9341,1.7383
1.1295,1.2423,2.1186,0.5229,0.7151,0.0939,1.8930,1.4258,0.9964
4.5621,4.1006,3.5448,2.4307,3.3021,3.4569,3.3696,3.0297,2.2177
5.0908,3.4172,2.6895,3.4216,2.9770,2.2923,3.3115,3.5670,3.6449
2.7842,3.2362,2.8615,4.2948,4.3673,3.3157,4.0742,3.9603,3.9301
3.6243,2.9837,3.6246,3.3233,3.4545,3.1458,3.7579,2.9683,3.0242
3.1272,2.9700,3.5604,4.1346,3.3807,2.6341,3.9159,3.6075,4.2882
2.4840,1.5275,1.0760,0.4835,2.2987,1.7357,2.9329,1.9862,2.0539
3.3136,2.3579,2.5789,1.7943,1.8471,2.0343,3.2347,3.3937,2.7303
3.5714,3.4528,3.1618,3.7321,3.7815,4.1141,2.5659,3.6902,2.2834
3.6778,4.9047,3.9825,3.7981,3.4225,2.9936,2.9885,4.5198,4.1616
3.4070,2.3823,2.9622,2.8011,3.2817,4.7367,3.5752,3.5632,3.6292
3.0312,2.5441,2.9593,3.9175,4.1105,5.1209,4.1468,3.9177,4.3236
2.9649,2.4353,3.0067,3.8567,3.7722,3.5220,3.5120,3.6310,3.5823
3.5258,3.4652,4.0088,3.3879,4.2400,3.3639,3.1228,3.9381,3.9594
2.9968,3.8647,4.2809,4.5360,4.2568,4.0324,3.3722,5.2257,4.5924
1.9700,1.9847,0.7921,1.5724,1.4403,2.8621,0.5841,1.5301,1.1133
1.6006,2.7718,3.3938,3.2705,1.8392,3.2913,2.5112,1.1271,3.4351
3.0220,3.6617,3.8376,3.8860,4.4652,3.3763,3.9723,4.4809,5.4924
3.0941,2.8059,2.6554,3.5309,3.1547,2.6392,3.3353,4.2678,3.3710
3.5442,4.3090,4.0711,3.7995,2.7023,2.7095,3.7490,2.1070,3.5370
2.6444,3.0337,3.0792,2.8642,1.9329,2.2720,2.1996,1.0891,1.5333
2.7113,2.2473,2.6774,0.4201,0.9156,1.7439,0.7549,-0.1288,0.2059
1.9571,1.9525,1.8007,1.7390,2.0599,2.2478,2.8341,2.5194,3.7004
2.2595,2.6254,1.9889,3.0410,4.5154,2.9956,4.2427,3.2296,3.4621
3.1425,3.8728,3.5136,2.9822,2.8939,3.5418,2.7789,3.4333,3.7141
3.1340,2.9064,3.2566,1.8543,0.4488,2.6624,1.1054,2.4629,2.8653
1.7019,1.1071,2.3032,1.8226,2.3769,2.7854,1.7982,1.9037,1.9504
3.8410,4.2613,4.3822,3.7724,3.0370,3.8780,2.6954,2.9644,2.4766
0.9752,1.6341,0.9946,2.4795,2.6206,2.4413,2.8115,2.4275,1.8960
2.4271,0.8273,1.9236,2.5388,1.8490,1.4124,2.0704,1.4495,2.6473
3.7315,3.2583,2.9989,2.6969,2.5538,3.4500,4.0935,2.3543,2.8419
3.3050,3.2513,3.1872,4.4116,3.7008,3.7906,3.6325,4.7007,3.7944
3.4433,3.4111,4.5730,2.6636,3.6705,3.1579,2.3164,2.2255,2.3233
2.8926,2.3097,2.5866,2.3015,3.5199,2.3523,2.6310,2.5636,3.1170
2.3653,3.0523,2.6993,3.7515,3.8164,3.4859,2.9613,4.3484,2.3200
4.8843,6.0912,4.7901,4.3157,5.9112,5.4841,4.7140,4.9390,3.8676
3.5544,2.4222,4.3215,2.8500,2.6103,3.6892,2.9084,2.7070,2.2547
3.0811,3.6433,3.0730,3.6547,2.5738,4.1545,4.6149,3.1907,4.3399
3.7466,2.4870,2.4941,5.0656,3.7350,3.9598,4.0403,4.5932,3.8537
3.6796,4.4969,3.3612,4.5447,3.6503,4.6317,4.4490,4.1966,4.5007
2.1179,3.4126,2.7454,3.3333,2.9110,4.8994,3.8702,3.6659,3.2529
3.7778,2.8412,3.7432,2.6439,1.7474,2.9742,2.9290,2.8185,3.3553
2.3530,1.8736,2.3428,3.2777,3.1205,2.4695,3.3032,3.5714,2.8973
3.2123,3.2958,2.1070,2.9984,3.6379,2.6208,2.7126,1.5432,1.8098
3.8207,2.7730,3.1779,2.2794,2.7849,3.1907,3.5517,3.8514,3.6724
3.0932,4.3364,4.1418,0.8783,3.2471,2.6596,3.2516,2.1019,2.8229
2.5254,2.7865,2.8484,3.6260,3.8946,3.1649,3.6380,3.9397,3.8979
3.3269,3.8996,4.6314,2.4534,1.6293,2.1443,2.8997,2.4707,3.3582
1.6794,2.4626,2.0053,2.7718,2.8466,2.8445,1.0501,1.1690,2.0653
2.5221,2.6671,2.8785,1.7504,1.8757,2.5516,3.9406,3.0461,3.6178
4.0285,3.2164,4.2867,3.3548,3.1738,2.4803,4.1671,3.8634,3.3950
3.4818,2.8699,3.3426,4.0442,3.2772,2.7427,1.7666,3.5629,3.0450
5.6458,4.9798,4.9217,4.3055,3.0113,3.8141,3.3000,3.4334,2.8861
2.8148,2.6837,3.2891,1.8386,2.0235,2.2683,2.6060,2.2907,3.1471
3.2846,2.8378,2.6323,1.0402,1.6623,2.7408,1.9358,0.0168,1.8614
1.0352,0.4861,1.2894,2.5652,2.0931,3.0421,1.6652,2.6136,2.5791
2.6772,2.5202,1.3015,3.1348,3.3382,4.0584,3.1975,2.0679,2.3420
1.8146,1.9096,2.8716,2.7193,2.6852,2.9057,2.4136,1.9048,2.0734
3.8873,4.6844,3.9182,3.7505,5.4915,5.1664,4.7363,3.8483,4.1436
2.8914,2.1179,2.3198,1.9469,2.4187,2.4128,2.7394,2.2326,2.5348
3.5019,2.4360,2.9199,2.6121,3.4673,2.7881,3.4962,3.4268,3.7943
4.5346,4.7668,5.4658,2.6101,3.2551,3.7168,3.4246,3.5887,4.1218
3.5331,3.0554,3.0999,2.0380,3.6452,3.1201,3.2782,4.2009,3.5194
`

func TestLatentMLCFAMatchesPythonBenchmark(t *testing.T) {
	// Add 1 missing row and 1 non-numeric row to verify explicit listwise missing handling.
	csvWithMissing := mlBenchmarkCSV +
		",2.0,3.0,2.0,2.0,2.0,2.0,2.0,2.0\n" +
		"2.0,bad,3.0,2.0,2.0,2.0,2.0,2.0,2.0\n"

	report, err := Analyze(strings.NewReader(csvWithMissing), Options{
		CFA: &CFAOptions{
			Estimator: CFAEstimatorMLLatent,
			Constructs: []CFAConstructOptions{
				{Name: "服务感知", Columns: []string{"x1", "x2", "x3"}},
				{Name: "品牌信任", Columns: []string{"m1", "m2", "m3"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("Analyze ML CFA failed: %v", err)
	}
	cfa := report.CFA
	if cfa == nil || cfa.Result == nil {
		t.Fatalf("expected ML CFA result, got %+v", cfa)
	}
	if cfa.MethodVersion != CFAEstimatorMLLatent || cfa.MethodLabel != cfaLabelMLLatent {
		t.Fatalf("unexpected ML CFA metadata: version=%q label=%q", cfa.MethodVersion, cfa.MethodLabel)
	}
	if cfa.Converged == nil || !*cfa.Converged {
		t.Fatalf("expected ML CFA converged=true, got %+v (iter=%d)", cfa.Converged, cfa.Iterations)
	}
	if cfa.Included != 100 || cfa.Missing != 1 || cfa.NonNumeric != 1 {
		t.Fatalf("listwise counts got (%d,%d,%d), want (100,1,1)", cfa.Included, cfa.Missing, cfa.NonNumeric)
	}

	// Independent Python covariance-scale marker-variable ML reference (N=100, p=6, q=13, df=8):
	wantStd := [][]float64{
		{0.823515, 0.872052, 0.840720},
		{0.831925, 0.777280, 0.798913},
	}
	wantUnstd := [][]float64{
		{1.0, 1.109330, 1.025193},
		{1.0, 0.946631, 0.891041},
	}
	res := cfa.Result
	for cIdx := range 2 {
		for j := range 3 {
			it := res.Constructs[cIdx].Items[j]
			assertNear(t, "ML CFA std loading", it.Loading, wantStd[cIdx][j], 1e-3)
			if it.UnstandardizedLoading == nil || it.StdError == nil || it.ErrorVariance == nil {
				t.Fatalf("expected ML CFA item unstd/SE/errorVar populated: %+v", it)
			}
			assertNear(t, "ML CFA unstd loading", *it.UnstandardizedLoading, wantUnstd[cIdx][j], 1e-3)
			if *it.StdError <= 0 || *it.ErrorVariance <= 0 {
				t.Fatalf("expected positive SE and errorVar: %+v", it)
			}
		}
	}
	assertNear(t, "ML CFA latent corr", res.CorrelationMatrix[0][1], 0.665312, 1e-3)

	if res.FitIndices == nil || res.FitIndices.PValue == nil || res.FitIndices.CFI == nil || res.FitIndices.TLI == nil || res.FitIndices.RMSEA == nil {
		t.Fatalf("expected ML CFA fitIndices with pValue, got %+v", res.FitIndices)
	}
	fi := res.FitIndices
	if fi.DF != 8 {
		t.Fatalf("ML CFA df got %d, want 8", fi.DF)
	}
	assertNear(t, "ML CFA chi2", fi.ChiSquare, 7.224113, 1e-3)
	assertNear(t, "ML CFA CFI", *fi.CFI, 1.000000, 1e-3)
	assertNear(t, "ML CFA TLI", *fi.TLI, 1.004598, 1e-3)
	assertNear(t, "ML CFA RMSEA", *fi.RMSEA, 0.000000, 1e-3)
	assertNear(t, "ML CFA SRMR", fi.SRMR, 0.029193, 1e-3)
	if *fi.PValue <= 0 || *fi.PValue > 1 {
		t.Fatalf("invalid ML CFA p-value: %v", *fi.PValue)
	}
	t.Logf("Go ML CFA: iter=%d chi2=%.6f df=%d p=%.6f cfi=%.6f tli=%.6f rmsea=%.6f srmr=%.6f phi=%.6f",
		cfa.Iterations, fi.ChiSquare, fi.DF, *fi.PValue, *fi.CFI, *fi.TLI, *fi.RMSEA, fi.SRMR, res.CorrelationMatrix[0][1])
}

func TestLatentMLSEMMatchesPythonBenchmark(t *testing.T) {
	report, err := Analyze(strings.NewReader(mlBenchmarkCSV), Options{
		SEM: &SEMOptions{
			Estimator: SEMEstimatorMLLatent,
			Constructs: []CFAConstructOptions{
				{Name: "服务感知", Columns: []string{"x1", "x2", "x3"}},
				{Name: "品牌信任", Columns: []string{"m1", "m2", "m3"}},
				{Name: "复购意愿", Columns: []string{"y1", "y2", "y3"}},
			},
			Paths: []SEMPathOptions{
				{From: "服务感知", To: "品牌信任"},
				{From: "服务感知", To: "复购意愿"},
				{From: "品牌信任", To: "复购意愿"},
			},
		},
	})
	if err != nil {
		t.Fatalf("Analyze ML SEM failed: %v", err)
	}
	sem := report.SEM
	if sem == nil || sem.Result == nil {
		t.Fatalf("expected ML SEM result, got %+v", sem)
	}
	if sem.MethodVersion != SEMEstimatorMLLatent || sem.MethodLabel != semLabelMLLatent {
		t.Fatalf("unexpected ML SEM metadata: version=%q label=%q", sem.MethodVersion, sem.MethodLabel)
	}
	if sem.Converged == nil || !*sem.Converged {
		t.Fatalf("expected ML SEM converged=true, got %+v (iter=%d)", sem.Converged, sem.Iterations)
	}

	// Independent Python covariance-scale marker-variable ML SEM reference (N=100, p=9, q=21, df=24):
	wantStdLoads := [][]float64{
		{0.829750, 0.864700, 0.843267},
		{0.836844, 0.817003, 0.749125},
		{0.786056, 0.854607, 0.812063},
	}
	res := sem.Result
	for cIdx := range 3 {
		for j := range 3 {
			assertNear(t, "ML SEM std loading", res.Constructs[cIdx].Items[j].Loading, wantStdLoads[cIdx][j], 1e-3)
		}
	}

	wantStdBetas := []float64{0.654615, 0.145310, 0.810273}
	wantUnstdBetas := []float64{0.677829, 0.126413, 0.680762}
	for i := range 3 {
		p := res.Paths[i]
		assertNear(t, "ML SEM std beta", p.Beta, wantStdBetas[i], 1e-3)
		if p.UnstandardizedBeta == nil {
			t.Fatalf("expected unstandardizedBeta on ML SEM path %d", i)
		}
		assertNear(t, "ML SEM unstd beta", *p.UnstandardizedBeta, wantUnstdBetas[i], 1e-3)
		if p.StdError <= 0 || p.TStat == nil || math.IsNaN(*p.TStat) {
			t.Fatalf("expected valid SE and z/t stat on ML SEM path %d: %+v", i, p)
		}
	}

	assertNear(t, "ML SEM R2(M)", *res.Endogenous[0].RSquared, 0.428521, 1e-3)
	assertNear(t, "ML SEM R2(Y)", *res.Endogenous[1].RSquared, 0.831808, 1e-3)

	if res.FitIndices == nil || res.FitIndices.PValue == nil || res.FitIndices.CFI == nil || res.FitIndices.TLI == nil || res.FitIndices.RMSEA == nil {
		t.Fatalf("expected ML SEM fitIndices with pValue, got %+v", res.FitIndices)
	}
	fi := res.FitIndices
	if fi.DF != 24 {
		t.Fatalf("ML SEM df got %d, want 24", fi.DF)
	}
	assertNear(t, "ML SEM chi2", fi.ChiSquare, 25.559329, 1e-3)
	assertNear(t, "ML SEM CFI", *fi.CFI, 0.997148, 1e-3)
	assertNear(t, "ML SEM TLI", *fi.TLI, 0.995722, 1e-3)
	assertNear(t, "ML SEM RMSEA", *fi.RMSEA, 0.025618, 1e-3)
	assertNear(t, "ML SEM SRMR", fi.SRMR, 0.036144, 1e-3)
	t.Logf("Go ML SEM: iter=%d chi2=%.6f df=%d p=%.6f cfi=%.6f tli=%.6f rmsea=%.6f srmr=%.6f betas=[%.6f, %.6f, %.6f] R2=[%.6f, %.6f]",
		sem.Iterations, fi.ChiSquare, fi.DF, *fi.PValue, *fi.CFI, *fi.TLI, *fi.RMSEA, fi.SRMR,
		res.Paths[0].Beta, res.Paths[1].Beta, res.Paths[2].Beta,
		*res.Endogenous[0].RSquared, *res.Endogenous[1].RSquared)
}

func TestLatentMLIdentifiabilitySingularityAndEdgeCases(t *testing.T) {
	// 1. Under-identified 1-factor 2-indicator model: p=2, moments=3, q=4 -> df=-1 < 0
	if _, reason := buildMLSpec(
		[]CFAConstructOptions{{Name: "F1", Columns: []string{"x1", "x2"}}},
		[][2]int{{0, 2}},
		nil,
		false,
	); reason != "MODEL_NOT_IDENTIFIED" {
		t.Fatalf("expected MODEL_NOT_IDENTIFIED for 1-factor 2-indicator model, got %q", reason)
	}

	// 2. Single-indicator construct without fixed error variance -> MODEL_NOT_IDENTIFIED
	if _, reason := buildMLSpec(
		[]CFAConstructOptions{
			{Name: "F1", Columns: []string{"x1"}},
			{Name: "F2", Columns: []string{"m1", "m2", "m3"}},
		},
		[][2]int{{0, 1}, {1, 4}},
		nil,
		false,
	); reason != "MODEL_NOT_IDENTIFIED" {
		t.Fatalf("expected MODEL_NOT_IDENTIFIED for single-indicator construct, got %q", reason)
	}

	// 3. Singular / perfectly collinear covariance matrix (x3 = x1 + x2) -> SINGULAR_COVARIANCE_MATRIX
	var singularLines []string
	singularLines = append(singularLines, "x1,x2,x3,m1,m2,m3")
	for i := 1; i <= 20; i++ {
		x1 := float64(i)
		x2 := float64((i*7)%11 + 1)
		x3 := x1 + x2 // exact linear combination
		m1 := float64((i*3)%9 + 2)
		m2 := float64((i*5)%13 + 1)
		m3 := float64((i*2)%7 + 3)
		singularLines = append(singularLines, strings.Join([]string{
			jsonNum(x1), jsonNum(x2), jsonNum(x3), jsonNum(m1), jsonNum(m2), jsonNum(m3),
		}, ","))
	}
	singReport, err := Analyze(strings.NewReader(strings.Join(singularLines, "\n")+"\n"), Options{
		CFA: &CFAOptions{
			Estimator: CFAEstimatorMLLatent,
			Constructs: []CFAConstructOptions{
				{Name: "F1", Columns: []string{"x1", "x2", "x3"}},
				{Name: "F2", Columns: []string{"m1", "m2", "m3"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error on singular matrix: %v", err)
	}
	if singReport.CFA == nil || singReport.CFA.Result != nil || singReport.CFA.UnavailableReason != "SINGULAR_COVARIANCE_MATRIX" {
		t.Fatalf("expected SINGULAR_COVARIANCE_MATRIX, got %+v", singReport.CFA)
	}

	// 4. Insufficient sample size for ML (N=6 <= p+1 for p=6) -> INSUFFICIENT_ROWS
	smallCSV := strings.Join(strings.Split(strings.TrimSpace(mlBenchmarkCSV), "\n")[:7], "\n") + "\n"
	smallReport, err := Analyze(strings.NewReader(smallCSV), Options{
		CFA: &CFAOptions{
			Estimator: CFAEstimatorMLLatent,
			Constructs: []CFAConstructOptions{
				{Name: "F1", Columns: []string{"x1", "x2", "x3"}},
				{Name: "F2", Columns: []string{"m1", "m2", "m3"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error on small sample: %v", err)
	}
	if smallReport.CFA == nil || smallReport.CFA.Result != nil || smallReport.CFA.UnavailableReason != "INSUFFICIENT_ROWS" {
		t.Fatalf("expected INSUFFICIENT_ROWS for N=6 p=6 ML CFA, got %+v", smallReport.CFA)
	}

	// 5. Invalid estimator rejected
	if _, err := Analyze(strings.NewReader(mlBenchmarkCSV), Options{
		CFA: &CFAOptions{
			Estimator: "unknown_estimator",
			Constructs: []CFAConstructOptions{
				{Name: "F1", Columns: []string{"x1", "x2"}},
				{Name: "F2", Columns: []string{"m1", "m2"}},
			},
		},
	}); err == nil {
		t.Fatalf("expected error for unknown CFA estimator")
	}
	if _, err := Analyze(strings.NewReader(mlBenchmarkCSV), Options{
		SEM: &SEMOptions{
			Estimator: "unknown_estimator",
			Constructs: []CFAConstructOptions{
				{Name: "F1", Columns: []string{"x1", "x2"}},
				{Name: "F2", Columns: []string{"m1", "m2"}},
			},
			Paths: []SEMPathOptions{{From: "F1", To: "F2"}},
		},
	}); err == nil {
		t.Fatalf("expected error for unknown SEM estimator")
	}
}

func TestLatentMLWithholdsLocallyUnidentifiedResults(t *testing.T) {
	// Two internally correlated indicator pairs with zero cross-construct correlation.
	// The observed covariance is positive definite and the model has df=1, but each
	// pair identifies only its loading product when the latent correlation/path is zero.
	var csv strings.Builder
	csv.WriteString("x1,x2,y1,y2\n")
	for row := range 16 {
		contrast := func(col uint) float64 { return 1 - 2*float64(bits.OnesCount(uint(row)&col)%2) }
		csv.WriteString(strings.Join([]string{
			jsonNum(contrast(1)), jsonNum(0.6*contrast(1) + 0.8*contrast(2)),
			jsonNum(contrast(4)), jsonNum(0.6*contrast(4) + 0.8*contrast(8)),
		}, ",") + "\n")
	}
	constructs := []CFAConstructOptions{
		{Name: "X", Columns: []string{"x1", "x2"}},
		{Name: "Y", Columns: []string{"y1", "y2"}},
	}
	report, err := Analyze(strings.NewReader(csv.String()), Options{
		CFA: &CFAOptions{Constructs: constructs, Estimator: CFAEstimatorMLLatent},
		SEM: &SEMOptions{Constructs: constructs, Paths: []SEMPathOptions{{From: "X", To: "Y"}}, Estimator: SEMEstimatorMLLatent},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfa := report.CFA; cfa.Result != nil || cfa.UnavailableReason != "LOCAL_IDENTIFICATION_FAILED" || cfa.Converged == nil || !*cfa.Converged {
		t.Errorf("CFA should converge but withhold locally unidentified results: %+v", cfa)
	}
	if sem := report.SEM; sem.Result != nil || sem.UnavailableReason != "LOCAL_IDENTIFICATION_FAILED" || sem.Converged == nil || !*sem.Converged {
		t.Errorf("SEM should converge but withhold locally unidentified results: %+v", sem)
	}
}

func TestLatentMLFisherRejectsNearlyUnidentifiedParameters(t *testing.T) {
	// Two indicator pairs have full formal rank for nonzero factor correlation,
	// but it becomes numerically impossible to separate each pair's loadings as
	// that correlation approaches zero.
	spec, reason := buildMLSpec(nil, [][2]int{{0, 2}, {2, 4}}, nil, false)
	if reason != "" {
		t.Fatal(reason)
	}
	logErrorVariance := math.Log(0.36 - mlThetaFloor)
	params := []float64{0.8, 0.8, 0.8, 0.8, 0.2, logErrorVariance, logErrorVariance, logErrorVariance, logErrorVariance}
	if computeFisherCovariance(spec, params, spec.forward(params), 100) == nil {
		t.Fatal("moderate factor correlation should identify both loading pairs")
	}
	params[spec.offCorr] = 3e-6
	if computeFisherCovariance(spec, params, spec.forward(params), 100) != nil {
		t.Fatal("near-zero factor correlation should fail the numerical rank check")
	}
}

func TestLatentMLFitIndicesWithWeakBaseline(t *testing.T) {
	// A two-variable correlation matrix with χ²_baseline = 0.5 < df_baseline = 1.
	// Provide two target discrepancies so the zero denominator and positive target
	// denominator cases of CFI are distinguishable, even though TLI is unavailable for both.
	const n, df = 21, 1
	logDet := -0.5 / float64(n-1)
	rho := math.Sqrt(-math.Expm1(logDet))
	obs := [][]float64{{1, rho}, {rho, 1}}
	for _, tc := range []struct {
		name       string
		modelChiSq float64
		wantCFI    string
	}{
		{name: "both excesses zero", modelChiSq: 0.75},
		{name: "positive target excess", modelChiSq: 1.25, wantCFI: "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fit := fitIndicesJSON(t, computeCovarianceFitIndices(obs, logDet, obs, tc.modelChiSq/float64(n-1), n, df))
			if got := string(fit["cfi"]); got != tc.wantCFI {
				t.Errorf("CFI JSON = %q, want %q (empty means omitted)", got, tc.wantCFI)
			}
			if _, ok := fit["tli"]; ok {
				t.Errorf("weak baseline should omit TLI: %s", fit["tli"])
			}
			for _, field := range []string{"chiSquare", "pValue", "rmsea", "srmr"} {
				if _, ok := fit[field]; !ok {
					t.Errorf("weak baseline should retain %s", field)
				}
			}
		})
	}
}

func TestLatentMLFitIndicesWithZeroDegreesOfFreedom(t *testing.T) {
	obs := [][]float64{{1, 0.5}, {0.5, 1}}
	fit := fitIndicesJSON(t, computeCovarianceFitIndices(obs, math.Log(0.75), obs, 0, 21, 0))
	for _, field := range []string{"pValue", "cfi", "tli", "rmsea"} {
		if _, ok := fit[field]; ok {
			t.Errorf("df=0 should omit %s, got %s", field, fit[field])
		}
	}
	if string(fit["chiSquare"]) != "0" || string(fit["srmr"]) != "0" {
		t.Errorf("df=0 should retain descriptive fit: %v", fit)
	}
}

func fitIndicesJSON(t *testing.T, fit *SEMFitIndices) map[string]json.RawMessage {
	t.Helper()
	if fit == nil {
		t.Fatal("expected fit indices")
	}
	b, err := json.Marshal(fit)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func TestLegacyScreeningAndCompositeReportsBackwardCompatible(t *testing.T) {
	// 1. Default (omitted) estimator explicitly labels pca_screening_v1 / composite_path_v1.
	rep, err := Analyze(strings.NewReader(mlBenchmarkCSV), Options{
		CFA: &CFAOptions{
			Constructs: []CFAConstructOptions{
				{Name: "F1", Columns: []string{"x1", "x2", "x3"}},
				{Name: "F2", Columns: []string{"m1", "m2", "m3"}},
			},
		},
		SEM: &SEMOptions{
			Constructs: []CFAConstructOptions{
				{Name: "F1", Columns: []string{"x1", "x2", "x3"}},
				{Name: "F2", Columns: []string{"m1", "m2", "m3"}},
			},
			Paths: []SEMPathOptions{{From: "F1", To: "F2"}},
		},
	})
	if err != nil {
		t.Fatalf("Analyze legacy default failed: %v", err)
	}
	if rep.CFA.MethodVersion != CFAEstimatorPCAScreening || rep.CFA.MethodLabel != cfaLabelPCAScreening {
		t.Fatalf("expected legacy CFA method labels, got version=%q label=%q", rep.CFA.MethodVersion, rep.CFA.MethodLabel)
	}
	if rep.SEM.MethodVersion != SEMEstimatorCompositePath || rep.SEM.MethodLabel != semLabelCompositePath {
		t.Fatalf("expected legacy SEM method labels, got version=%q label=%q", rep.SEM.MethodVersion, rep.SEM.MethodLabel)
	}

	// 2. Historical saved JSON without estimator/methodVersion/methodLabel/converged unmarshals cleanly.
	legacyJSON := `{
		"totalRows": 20, "valid": 20, "invalid": 0, "pending": 0,
		"cfa": {
			"constructs": [{"name":"A","columns":["x1","x2"]},{"name":"B","columns":["m1","m2"]}],
			"included": 20, "missing": 0, "nonNumeric": 0,
			"result": {
				"constructs": [
					{"name":"A","items":[{"column":"x1","loading":0.85},{"column":"x2","loading":0.82}],"cr":0.82,"ave":0.70,"sqrtAve":0.836,"maxInterConstructAbsCorr":0.4,"convergentValid":true,"discriminantValid":true},
					{"name":"B","items":[{"column":"m1","loading":0.88},{"column":"m2","loading":0.80}],"cr":0.83,"ave":0.71,"sqrtAve":0.842,"maxInterConstructAbsCorr":0.4,"convergentValid":true,"discriminantValid":true}
				],
				"correlationMatrix": [[1,0.4],[0.4,1]],
				"discriminantValid": true,
				"fitIndices": {"chiSquare": 4.3, "df": 1, "pValue": 0.04, "cfi": 0.92, "tli": 0.88, "rmsea": 0.06, "srmr": 0.05}
			}
		}
	}`
	var decoded Report
	if err := json.Unmarshal([]byte(legacyJSON), &decoded); err != nil {
		t.Fatalf("failed to unmarshal legacy report JSON: %v", err)
	}
	if decoded.CFA == nil || decoded.CFA.Result == nil || decoded.CFA.Estimator != "" || decoded.CFA.MethodVersion != "" {
		t.Fatalf("unexpected decoded historical CFA: %+v", decoded.CFA)
	}
	fit := decoded.CFA.Result.FitIndices
	if fit == nil || fit.CFI == nil || *fit.CFI != 0.92 || fit.TLI == nil || *fit.TLI != 0.88 || fit.RMSEA == nil || *fit.RMSEA != 0.06 {
		t.Fatalf("expected historical numeric fit indices to decode unchanged: %+v", fit)
	}

	// 3. MapSettings preserves estimator choice.
	mapped, _, err := MapSettings(
		Options{
			CFA: &CFAOptions{
				Estimator: CFAEstimatorMLLatent,
				Constructs: []CFAConstructOptions{
					{Name: "A", Columns: []string{"x1", "x2"}},
					{Name: "B", Columns: []string{"m1", "m2"}},
				},
			},
			SEM: &SEMOptions{
				Estimator: SEMEstimatorMLLatent,
				Constructs: []CFAConstructOptions{
					{Name: "A", Columns: []string{"x1", "x2"}},
					{Name: "B", Columns: []string{"m1", "m2"}},
				},
				Paths: []SEMPathOptions{{From: "A", To: "B"}},
			},
		},
		[]string{"x1", "x2", "m1", "m2"},
		[]string{"nx1", "nx2", "nm1", "nm2"},
		[]FieldPair{{From: "x1", To: "nx1"}, {From: "x2", To: "nx2"}, {From: "m1", To: "nm1"}, {From: "m2", To: "nm2"}},
		"",
	)
	if err != nil {
		t.Fatalf("MapSettings failed: %v", err)
	}
	if mapped.CFA.Estimator != CFAEstimatorMLLatent || mapped.SEM.Estimator != SEMEstimatorMLLatent {
		t.Fatalf("MapSettings did not preserve ML estimator: cfa=%q sem=%q", mapped.CFA.Estimator, mapped.SEM.Estimator)
	}
}

func jsonNum(v float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
