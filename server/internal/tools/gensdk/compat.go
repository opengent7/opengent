package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

var extendedOperationPrefixes = []string{
	"CreateGatewayMcpServer",
	"MigrateInstanceTarget",
	"ListTargetReclaimablePlacements",
	"DestroyTargetReclaimablePlacement",
	"GetMultiCloudRollout",
	"UpdateMultiCloudRollout",
	"ResolveMultiCloudTransition",
	"ClearMultiCloudFreshCreateGrant",
	"UpdateGatewayMcpServer",
	"UpdateMcpServerConfig",
	"TestMcpServer",
	"ListMcpServerRequests",
	"ListMcpProxyRequests",
	"ListModelGatewayPolicies",
	"CreateModelGatewayPolicy",
	"GetModelGatewayPolicy",
	"UpdateModelGatewayPolicy",
	"DeleteModelGatewayPolicy",
	"EvaluateModelGatewayPolicies",
	"CheckSandboxDriver",
	"GetK8sRbacManifest",
	"CheckK8sCredential",
	"ReconcileModelRouteAutoGroups",
	"LookupModelGatewayCatalogMetadata",
	"ListModelRouteGroupsHealth",
	"ListLlmUsageRequestAttempts",
	"SimulateModelGatewayRouting",
	"TestModelGatewayPiiMasking",
	"GetProjectLlmBudget",
	"UpdateProjectLlmBudget",
	"ListCapabilityMarketplace",
	"InstallCapabilityMarketplaceItem",
	"RegisterRuntimeFromImage",
	"GetRuntimeRegistrationSettings",
	"UpdateRuntimeRegistrationSettings",
	"ListProviderDefinitions",
	"ListTenantProviders",
	"UpdateTenantProvider",
	"GetMyProviderConfigs",
	"ListRuntimeCliOverrides",
	"CreateRuntimeCliOverride",
	"BlockRuntimeCliOverride",
	"DeleteRuntimeCliOverride",
	"GetPlatformProviderPolicy",
	"UpdatePlatformProviderPolicy",
	"ListProviderRequests",
	"CreateProviderRequest",
	"ApproveProviderRequest",
	"RejectProviderRequest",
	"AddModelGatewayProviderPluginAPIKey",
	"AuthorizeMcpServerOAuth",
	"BatchImportSkills",
	"CompleteMcpOAuthCallback",
	"CreateAlertChannel",
	"CreateInstruction",
	"CreateProviderFromMagpiePlugin",
	"CreateSubagent",
	"CreateTenantOtlpExporter",
	"DeleteAlertChannel",
	"DeleteInstruction",
	"DeleteModelGatewayProviderPlugin",
	"DeleteSubagent",
	"DeleteTenantOtlpExporter",
	"DiscoverMcpServerOAuth",
	"FinishModelGatewayProviderPluginOAuth",
	"GetAlertChannel",
	"GetInstruction",
	"GetLlmUsageRequestPayload",
	"GetMcpServerOAuthStatus",
	"GetModelGatewayProviderPlugin",
	"GetSubagent",
	"GetTenantOtlpExporter",
	"InstallModelGatewayProviderPlugin",
	"ListAlertChannels",
	"ListAlertDeliveries",
	"ListInstructions",
	"ListModelGatewayProviderPluginCatalog",
	"ListModelGatewayProviderPlugins",
	"ListSubagents",
	"ListTenantOtlpExporters",
	"ProbeSkillSource",
	"RevokeMcpServerOAuthToken",
	"StartModelGatewayProviderPluginOAuth",
	"SyncModelGatewayProviderPlugin",
	"ApproveModelGatewayProviderPluginEval",
	"RevokeModelGatewayProviderPluginEval",
	"TestAlertChannel",
	"TestTenantOtlpExporter",
	"UpdateAlertChannel",
	"UpdateInstruction",
	"UpdateModelGatewayProviderPlugin",
	"UpdateModelVirtualKey",
	"UpdateMyModelKey",
	"UpdateSubagent",
	"UpdateTenantOtlpExporter",
	"PreviewDeleteInstances",
	"PreviewDeleteModelGatewayProvider",
	"PreviewDeleteModelRouteGroup",
	"ListEvalSuites",
	"CreateEvalSuite",
	"GetEvalSuite",
	"SetEvalSuiteCapture",
	"ListEvalRuns",
	"StartEvalRun",
	"GetEvalRun",
	"FinishEvalRun",
	"ClaimEvalTrial",
	"GetEvalTrial",
	"DriveEvalTrial",
	"CompleteEvalTrial",
	"ListEvalTrialPayloads",
	"ListEvalRecordedFixtures",
	"CreateEvalRecordedFixture",
	"ApproveEvalRecordedFixture",
	"StartModelGatewayDeviceSignin",
	"GetModelGatewayDeviceSignin",
	"CancelModelGatewayDeviceSignin",
	"CompleteModelGatewayDeviceSigninCallback",
	"RefreshModelGatewayAccountUsage",
	"PreviewAgentVersionResolution",
	"SyncAgentUpstreamVersions",
	"UpgradeTenantAgentInstances",
	"UpgradeInstanceAgentVersions",
	"CompleteOIDCLogin",
	"GetInstanceContentAccess",
	"GetPlatformT3Policy",
	"UpdatePlatformT3Policy",
	"GetTenantT3Policy",
	"UpdateTenantT3Policy",
	"PreviewTenantT3Policy",
	"RollbackRuntimeRollout",
	"TestTenantSSODraft",
	"UpdateRuntimeVerificationSettings",
}

func isExtendedRawMethod(name string) bool {
	for _, p := range extendedOperationPrefixes {
		if name == p || name == p+"WithBody" {
			return true
		}
	}
	return false
}

func isExtendedRespMethod(name string) bool {
	for _, p := range extendedOperationPrefixes {
		if name == p+"WithResponse" || name == p+"WithBodyWithResponse" {
			return true
		}
	}
	return false
}

type byteSpan struct {
	start int
	end   int
}

type methodSig struct {
	name string
	ft   *ast.FuncType
}

func splitExtendedClientInterfaces(genDir string) error {
	clientPath := filepath.Join(genDir, "client.gen.go")
	src, err := os.ReadFile(clientPath) //nolint:gosec // 构建工具，路径来自 Makefile
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, clientPath, src, parser.ParseComments)
	if err != nil {
		return fmt.Errorf("parse %s: %w", clientPath, err)
	}

	var spans []byteSpan
	var rawMethods []methodSig
	var respMethods []methodSig

	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				ts, ok := sp.(*ast.TypeSpec)
				if !ok {
					continue
				}
				iface, ok := ts.Type.(*ast.InterfaceType)
				if !ok || iface.Methods == nil {
					continue
				}
				var match func(string) bool
				switch ts.Name.Name {
				case "ClientInterface":
					match = isExtendedRawMethod
				case "ClientWithResponsesInterface":
					match = isExtendedRespMethod
				default:
					continue
				}
				for _, m := range iface.Methods.List {
					if len(m.Names) != 1 || !match(m.Names[0].Name) {
						continue
					}
					spans = append(spans, fieldLineSpan(fset, src, m))
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil || len(d.Recv.List) != 1 {
				continue
			}
			star, ok := d.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			recv, ok := star.X.(*ast.Ident)
			if !ok {
				continue
			}
			switch {
			case recv.Name == "Client" && isExtendedRawMethod(d.Name.Name):
				rawMethods = append(rawMethods, methodSig{name: d.Name.Name, ft: d.Type})
			case recv.Name == "ClientWithResponses" && isExtendedRespMethod(d.Name.Name):
				respMethods = append(respMethods, methodSig{name: d.Name.Name, ft: d.Type})
			}
		}
	}

	if len(rawMethods) == 0 || len(respMethods) == 0 {
		return fmt.Errorf("expected extended methods in %s (raw=%d, resp=%d)", clientPath, len(rawMethods), len(respMethods))
	}
	sort.Slice(rawMethods, func(i, j int) bool { return rawMethods[i].name < rawMethods[j].name })
	sort.Slice(respMethods, func(i, j int) bool { return respMethods[i].name < respMethods[j].name })

	if len(spans) > 0 {
		sort.Slice(spans, func(i, j int) bool { return spans[i].start > spans[j].start })
		out := append([]byte(nil), src...)
		for _, sp := range spans {
			out = append(out[:sp.start], out[sp.end:]...)
		}
		if err := os.WriteFile(clientPath, out, 0o644); err != nil { //nolint:gosec // 生成的源码
			return err
		}
	}

	return writeExtendedClientFile(filepath.Join(genDir, "client_extended.gen.go"), rawMethods, respMethods)
}

func fieldLineSpan(fset *token.FileSet, src []byte, field *ast.Field) byteSpan {
	startPos := field.Pos()
	if field.Doc != nil {
		startPos = field.Doc.Pos()
	}
	start := fset.Position(startPos).Offset
	for start > 0 && src[start-1] != '\n' {
		start--
	}
	if start > 0 && src[start-1] == '\n' {
		if start >= 2 && src[start-2] == '\n' {
			start--
		}
	}
	end := fset.Position(field.End()).Offset
	for end < len(src) && src[end] != '\n' {
		end++
	}
	if end < len(src) && src[end] == '\n' {
		end++
	}
	return byteSpan{start: start, end: end}
}

func writeExtendedClientFile(path string, rawMethods, respMethods []methodSig) error {
	used := map[string]bool{"context": true, "fmt": true, "net/http": true}
	var all []*ast.FuncType
	for _, m := range rawMethods {
		all = append(all, m.ft)
	}
	for _, m := range respMethods {
		all = append(all, m.ft)
	}
	for _, ft := range all {
		ast.Inspect(ft, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			if id.Name == "io" {
				used["io"] = true
			}
			return true
		})
	}
	imports := make([]string, 0, len(used))
	for imp := range used {
		imports = append(imports, imp)
	}
	slices.Sort(imports)

	var b bytes.Buffer
	b.WriteString("// Code generated by server/internal/tools/gensdk from server/api/openapi.yaml. DO NOT EDIT.\n\npackage gen\n\nimport (\n")
	for _, imp := range imports {
		fmt.Fprintf(&b, "\t%q\n", imp)
	}
	b.WriteString(")\n\n")

	b.WriteString("// ClientInterfaceExtended extends ClientInterface with operations added after the published baseline,\n")
	b.WriteString("// preserving source compatibility for external implementations of ClientInterface.\n")
	b.WriteString("type ClientInterfaceExtended interface {\n\tClientInterface\n")
	for _, m := range rawMethods {
		fmt.Fprintf(&b, "\t%s%s\n", m.name, formatFuncSig(m.ft))
	}
	b.WriteString("}\n\n")

	b.WriteString("// ClientWithResponsesInterfaceExtended extends ClientWithResponsesInterface with operations added after the published baseline,\n")
	b.WriteString("// preserving source compatibility for external implementations of ClientWithResponsesInterface.\n")
	b.WriteString("type ClientWithResponsesInterfaceExtended interface {\n\tClientWithResponsesInterface\n")
	for _, m := range respMethods {
		fmt.Fprintf(&b, "\t%s%s\n", m.name, formatFuncSig(m.ft))
	}
	b.WriteString("}\n\n")

	for _, m := range rawMethods {
		fmt.Fprintf(&b, "// %s delegates to ClientInterfaceExtended when implemented by the wrapped ClientInterface.\n", m.name)
		fmt.Fprintf(&b, "func (c *ClientWithResponses) %s%s {\n", m.name, formatFuncSig(m.ft))
		b.WriteString("\text, ok := c.ClientInterface.(ClientInterfaceExtended)\n")
		b.WriteString("\tif !ok {\n")
		b.WriteString("\t\treturn nil, fmt.Errorf(\"client does not implement ClientInterfaceExtended\")\n")
		b.WriteString("\t}\n")
		fmt.Fprintf(&b, "\treturn ext.%s(%s)\n", m.name, strings.Join(callArgs(m.ft), ", "))
		b.WriteString("}\n\n")
	}

	b.WriteString("var (\n")
	b.WriteString("\t_ ClientInterface                      = (*Client)(nil)\n")
	b.WriteString("\t_ ClientInterfaceExtended              = (*Client)(nil)\n")
	b.WriteString("\t_ ClientInterface                      = (*ClientWithResponses)(nil)\n")
	b.WriteString("\t_ ClientInterfaceExtended              = (*ClientWithResponses)(nil)\n")
	b.WriteString("\t_ ClientWithResponsesInterface         = (*ClientWithResponses)(nil)\n")
	b.WriteString("\t_ ClientWithResponsesInterfaceExtended = (*ClientWithResponses)(nil)\n")
	b.WriteString(")\n")

	formatted, err := format.Source(b.Bytes())
	if err != nil {
		return fmt.Errorf("format %s: %w\n%s", path, err, b.String())
	}
	return os.WriteFile(path, formatted, 0o644) //nolint:gosec // 生成的源码
}

func formatFuncSig(ft *ast.FuncType) string {
	var b bytes.Buffer
	_ = printer.Fprint(&b, token.NewFileSet(), ft)
	return strings.TrimPrefix(b.String(), "func")
}

func callArgs(ft *ast.FuncType) []string {
	var args []string
	if ft.Params == nil {
		return args
	}
	for _, f := range ft.Params.List {
		_, variadic := f.Type.(*ast.Ellipsis)
		for _, n := range f.Names {
			if variadic {
				args = append(args, n.Name+"...")
			} else {
				args = append(args, n.Name)
			}
		}
	}
	return args
}
