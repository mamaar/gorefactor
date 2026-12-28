package mcp

import (
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// RegisterAllTools wires every gorefactor tool into the MCP server.
func RegisterAllTools(s *mcpsdk.Server, state *MCPServer) {
	// Recover from panics in any tool handler so a single bad refactoring
	// operation returns an error to the caller instead of crashing the
	// server process and disconnecting every client session. See
	// recoveryMiddleware's doc comment for the incident this covers.
	s.AddReceivingMiddleware(recoveryMiddleware(state.logger))
	s.AddReceivingMiddleware(refreshMiddleware(state))

	registerWorkspaceTools(s, state)
	registerMoveTools(s, state)
	registerRenameTools(s, state)
	registerExtractTools(s, state)
	registerInlineTools(s, state)
	registerGenerateTools(s, state)
	registerAnalysisTools(s, state)
	registerImportTools(s, state)
	registerFacadeTools(s, state)
	registerDependencyTools(s, state)
	registerBatchTools(s, state)
	registerChangeSignatureTools(s, state)
	registerContextTools(s, state)
	registerDeleteTools(s, state)
	registerFixTools(s, state)
	registerLintTools(s, state)
	registerDiagnosticTools(s, state)
	registerAdjacentLiteralsTools(s, state)
	registerWriteOnlyLocalsTools(s, state)
	registerTouchTools(s, state)
	registerMutationTools(s, state)
}

func registerAnalysisTools(s *mcpsdk.Server, state *MCPServer) {
	registerAnalyzeSymbol(s, state)

	registerFindImplementations(s, state)

	registerCallHierarchy(s, state)

	registerSemantics(s, state)

	registerPackageOutline(s, state)

	registerSearchSymbols(s, state)

	registerComplexity(s, state)

	registerUnused(s, state)

	registerReachableReferences(s, state)

	registerDetectVariadics(s, state)

	registerDetectUnusedParams(s, state)

	registerDependencyUsage(s, state)

	registerExtractionCandidates(s, state)

	registerDetectAlwaysNilErrors(s, state)

	registerDetectIfInitAssignments(s, state)

	registerFixIfInitAssignments(s, state)

	registerDetectMissingContextParams(s, state)

	registerDetectNilReceiverChecks(s, state)

	registerDetectNilNilReturns(s, state)

	registerDetectBooleanBranching(s, state)

	registerFixBooleanBranching(s, state)

	registerDetectDeepIfElseChains(s, state)

	registerFixDeepIfElseChains(s, state)

	registerDetectSwitchableIfChains(s, state)

	registerFixSwitchableIfChains(s, state)

	registerDetectEarlyReturns(s, state)

	registerFixEarlyReturns(s, state)

	registerDetectRedundantNegations(s, state)

	registerFixRedundantNegations(s, state)

	registerDetectImproperErrorWrapping(s, state)

	registerFixErrorWrapping(s, state)

	registerDetectEnvironmentBooleans(s, state)

	registerAnalyzeDependencies(s, state)
}
