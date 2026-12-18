package a

func serve(isProd bool) { // want `environment boolean parameter 'isProd' should be replaced with interface_implementation`
	use(isProd)
}

func use(isProd bool) {
	_ = isProd
}

func other(verbose bool) {
	use(verbose)
}
