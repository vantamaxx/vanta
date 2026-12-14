// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// Type/function aliases for the compiler package (compiler/): the
// frontend (AST, lexer, parser, printer, VType) lives there; the rest
// of the toolchain in package main keeps using the historic unqualified
// names. See compiler/README.md.

import "vanta/compiler"

type AssignExpr = compiler.AssignExpr
type BinaryExpr = compiler.BinaryExpr
type BlockExpr = compiler.BlockExpr
type BlockStmt = compiler.BlockStmt
type BoolLit = compiler.BoolLit
type BreakStmt = compiler.BreakStmt
type CallExpr = compiler.CallExpr
type ContinueStmt = compiler.ContinueStmt
type DeferStmt = compiler.DeferStmt
type DictLit = compiler.DictLit
type EnumDecl = compiler.EnumDecl
type EnumVariant = compiler.EnumVariant
type Expr = compiler.Expr
type ExprStmt = compiler.ExprStmt
type FieldExpr = compiler.FieldExpr
type FloatLit = compiler.FloatLit
type FnDecl = compiler.FnDecl
type FnExpr = compiler.FnExpr
type ForStmt = compiler.ForStmt
type IfExpr = compiler.IfExpr
type ImplDecl = compiler.ImplDecl
type ImportStmt = compiler.ImportStmt
type IndexExpr = compiler.IndexExpr
type IntLit = compiler.IntLit
type InterfaceDecl = compiler.InterfaceDecl
type LetStmt = compiler.LetStmt
type LetTupleStmt = compiler.LetTupleStmt
type Lexer = compiler.Lexer
type LinkDirectiveStmt = compiler.LinkDirectiveStmt
type ListLit = compiler.ListLit
type MatchArm = compiler.MatchArm
type MatchExpr = compiler.MatchExpr
type NilLit = compiler.NilLit
type Param = compiler.Param
type Parser = compiler.Parser
type PatEnum = compiler.PatEnum
type PatErr = compiler.PatErr
type PatField = compiler.PatField
type PatList = compiler.PatList
type PatLiteral = compiler.PatLiteral
type PatOk = compiler.PatOk
type PatSome = compiler.PatSome
type PatStruct = compiler.PatStruct
type PatTuple = compiler.PatTuple
type PatVar = compiler.PatVar
type PatWildcard = compiler.PatWildcard
type Pattern = compiler.Pattern
type PermissionDirective = compiler.PermissionDirective
type PermissionsStmt = compiler.PermissionsStmt
type RecvExpr = compiler.RecvExpr
type ReturnStmt = compiler.ReturnStmt
type SliceExpr = compiler.SliceExpr
type Span = compiler.Span
type SpawnExpr = compiler.SpawnExpr
type Stmt = compiler.Stmt
type StringInterpPart = compiler.StringInterpPart
type StringLit = compiler.StringLit
type StructDecl = compiler.StructDecl
type StructField = compiler.StructField
type ThrowStmt = compiler.ThrowStmt
type Token = compiler.Token
type TokenKind = compiler.TokenKind
type TryPropExpr = compiler.TryPropExpr
type TryStmt = compiler.TryStmt
type TupleLit = compiler.TupleLit
type TypeExpr = compiler.TypeExpr
type TypeExprKind = compiler.TypeExprKind
type UnaryExpr = compiler.UnaryExpr
type UnsafeStmt = compiler.UnsafeStmt
type VarExpr = compiler.VarExpr
type VType = compiler.VType
type printer = compiler.Printer
type WhileStmt = compiler.WhileStmt
type YieldStmt = compiler.YieldStmt

const (
	T_ANDAND                = compiler.T_ANDAND
	T_ANDEQ                 = compiler.T_ANDEQ
	T_ARROW                 = compiler.T_ARROW
	T_AS                    = compiler.T_AS
	T_ASSIGN                = compiler.T_ASSIGN
	T_AT                    = compiler.T_AT
	T_BANG                  = compiler.T_BANG
	T_BAR                   = compiler.T_BAR
	T_BITAND                = compiler.T_BITAND
	T_BITXOR                = compiler.T_BITXOR
	T_BREAK                 = compiler.T_BREAK
	T_CATCH                 = compiler.T_CATCH
	T_CHAN_KW               = compiler.T_CHAN_KW
	T_COALESCE              = compiler.T_COALESCE
	T_COLON                 = compiler.T_COLON
	T_COMMA                 = compiler.T_COMMA
	T_CONST                 = compiler.T_CONST
	T_CONTINUE              = compiler.T_CONTINUE
	T_DEFER                 = compiler.T_DEFER
	T_DOT                   = compiler.T_DOT
	T_DOTDOT                = compiler.T_DOTDOT
	T_DOTDOTEQ              = compiler.T_DOTDOTEQ
	T_ELSE                  = compiler.T_ELSE
	T_ENUM                  = compiler.T_ENUM
	T_EOF                   = compiler.T_EOF
	T_EQEQ                  = compiler.T_EQEQ
	T_EXTERN                = compiler.T_EXTERN
	T_FALSE                 = compiler.T_FALSE
	T_FATARROW              = compiler.T_FATARROW
	T_FINALLY               = compiler.T_FINALLY
	T_FLOAT                 = compiler.T_FLOAT
	T_FN                    = compiler.T_FN
	T_FOR                   = compiler.T_FOR
	T_GT                    = compiler.T_GT
	T_GTE                   = compiler.T_GTE
	T_IDENT                 = compiler.T_IDENT
	T_IF                    = compiler.T_IF
	T_ILLEGAL               = compiler.T_ILLEGAL
	T_IMPL                  = compiler.T_IMPL
	T_IMPORT                = compiler.T_IMPORT
	T_IN                    = compiler.T_IN
	T_INT                   = compiler.T_INT
	T_INTERFACE             = compiler.T_INTERFACE
	T_LBRACE                = compiler.T_LBRACE
	T_LBRACK                = compiler.T_LBRACK
	T_LET                   = compiler.T_LET
	T_LPAREN                = compiler.T_LPAREN
	T_LT                    = compiler.T_LT
	T_LTE                   = compiler.T_LTE
	T_MATCH                 = compiler.T_MATCH
	T_MINUS                 = compiler.T_MINUS
	T_MINUSEQ               = compiler.T_MINUSEQ
	T_MUT                   = compiler.T_MUT
	T_NONE                  = compiler.T_NONE
	T_NOTEQ                 = compiler.T_NOTEQ
	T_OPTCHAIN              = compiler.T_OPTCHAIN
	T_OREQ                  = compiler.T_OREQ
	T_OROR                  = compiler.T_OROR
	T_PERCENT               = compiler.T_PERCENT
	T_PERCENTEQ             = compiler.T_PERCENTEQ
	T_PIPE                  = compiler.T_PIPE
	T_PLUS                  = compiler.T_PLUS
	T_PLUSEQ                = compiler.T_PLUSEQ
	T_POWEQ                 = compiler.T_POWEQ
	T_QUESTION              = compiler.T_QUESTION
	T_RBRACE                = compiler.T_RBRACE
	T_RBRACK                = compiler.T_RBRACK
	T_RECEIVE               = compiler.T_RECEIVE
	T_RETURN                = compiler.T_RETURN
	T_RPAREN                = compiler.T_RPAREN
	T_SEMI                  = compiler.T_SEMI
	T_SHL                   = compiler.T_SHL
	T_SHLEQ                 = compiler.T_SHLEQ
	T_SHR                   = compiler.T_SHR
	T_SHREQ                 = compiler.T_SHREQ
	T_SINGLEQ_STRING_UNUSED = compiler.T_SINGLEQ_STRING_UNUSED
	T_SLASH                 = compiler.T_SLASH
	T_SLASHEQ               = compiler.T_SLASHEQ
	T_SPAWN                 = compiler.T_SPAWN
	T_STAR                  = compiler.T_STAR
	T_STAREQ                = compiler.T_STAREQ
	T_STARSTAR              = compiler.T_STARSTAR
	T_STRING                = compiler.T_STRING
	T_STRUCT                = compiler.T_STRUCT
	T_THROW                 = compiler.T_THROW
	T_TILDE                 = compiler.T_TILDE
	T_TRUE                  = compiler.T_TRUE
	T_TRY                   = compiler.T_TRY
	T_UNSAFE                = compiler.T_UNSAFE
	T_WHILE                 = compiler.T_WHILE
	T_XOREQ                 = compiler.T_XOREQ
	T_YIELD                 = compiler.T_YIELD
)

const (
	TypNamed      = compiler.TypNamed
	TypList       = compiler.TypList
	TypMap        = compiler.TypMap
	TypOption     = compiler.TypOption
	TypChan       = compiler.TypChan
	TypFn         = compiler.TypFn
	TypFixedArray = compiler.TypFixedArray
	TypTuple      = compiler.TypTuple
	TypRef        = compiler.TypRef
)

var (
	ParseSource     = compiler.ParseSource
	LexAll          = compiler.LexAll
	FormatSource    = compiler.FormatSource
	setDynWant      = compiler.SetDynWant
	keywords        = compiler.Keywords
	tInt            = compiler.TInt
	tFloat          = compiler.TFloat
	tBool           = compiler.TBool
	tString         = compiler.TString
	tVoid           = compiler.TVoid
	tAny            = compiler.TAny
	tNone           = compiler.TNone
	tError          = compiler.TError
	listOf          = compiler.ListOf
	optionOf        = compiler.OptionOf
	chanOf          = compiler.ChanOf
	mapOf           = compiler.MapOf
	resultOf        = compiler.ResultOf
	fnType          = compiler.FnType
	tupleOf         = compiler.TupleOf
	refOf           = compiler.RefOf
	isNumKind       = compiler.IsNumKind
	compatible      = compiler.Compatible
	spawnResultType = compiler.SpawnResultType
	unify           = compiler.Unify
	widenIfNone     = compiler.WidenIfNone
)

var (
	validatePermissionPath = compiler.ValidatePermissionPath
	isASCIILetter          = compiler.IsASCIILetter
	fnCompatible           = compiler.FnCompatible
	isConcrete             = compiler.IsConcrete
	cptrString             = compiler.CptrString
	cptrCompatible         = compiler.CptrCompatible
	ContainsYield          = compiler.ContainsYield
	FormatProgram          = compiler.FormatProgram
	NewLexer               = compiler.NewLexer
)

type baseExpr = compiler.BaseExpr
type baseStmt = compiler.BaseStmt
type basePat = compiler.BasePat

var (
	itoa            = compiler.Itoa
	extractComments = compiler.ExtractComments
)

type BaseExpr = compiler.BaseExpr
type BaseStmt = compiler.BaseStmt
type BasePat = compiler.BasePat

var (
	isAlpha = compiler.IsAlpha
	isAlnum = compiler.IsAlnum
)

var commentsPreserved = compiler.CommentsPreserved

type CallCtx = compiler.CallCtx
type Chunk = compiler.Chunk
type Compiler = compiler.Compiler
type EnumTypeVal = compiler.EnumTypeVal
type Env = compiler.Env
type ExportRef = compiler.ExportRef
type IFunc = compiler.IFunc
type Instr = compiler.Instr
type Interpreter = compiler.Interpreter
type Local = compiler.Local
type ModuleInfo = compiler.ModuleInfo
type Opcode = compiler.Opcode
type Program = compiler.Program
type SandboxConfig = compiler.SandboxConfig
type StructTypeVal = compiler.StructTypeVal
type UpvalueDesc = compiler.UpvalueDesc
type VArena = compiler.VArena
type VArray = compiler.VArray
type VBigInt = compiler.VBigInt
type VBoundMethod = compiler.VBoundMethod
type VBuiltin = compiler.VBuiltin
type VChan = compiler.VChan
type VConn = compiler.VConn
type VDatetime = compiler.VDatetime
type VDecimal = compiler.VDecimal
type VDict = compiler.VDict
type VEnumCtor = compiler.VEnumCtor
type VEnumVal = compiler.VEnumVal
type VFiber = compiler.VFiber
type VGenerator = compiler.VGenerator
type VHTTPRequest = compiler.VHTTPRequest
type VHTTPResponse = compiler.VHTTPResponse
type VHTTPServer = compiler.VHTTPServer
type VList = compiler.VList
type VListener = compiler.VListener
type VLoopSignal = compiler.VLoopSignal
type VM = compiler.VM
type VMClosure = compiler.VMClosure
type VMFunction = compiler.VMFunction
type VMUpvalue = compiler.VMUpvalue
type VMemoCache = compiler.VMemoCache
type VModule = compiler.VModule
type VOption = compiler.VOption
type VRawBuf = compiler.VRawBuf
type VRawPtr = compiler.VRawPtr
type VRef = compiler.VRef
type VRegex = compiler.VRegex
type VResult = compiler.VResult
type VReturnSignal = compiler.VReturnSignal
type VSet = compiler.VSet
type VStruct = compiler.VStruct
type VTuple = compiler.VTuple
type Value = compiler.Value
type VantaError = compiler.VantaError

var (
	contractExprText = compiler.ContractExprText
	stdlibNames      = compiler.StdlibNames
	optNorm          = compiler.OptNorm
	callOptionMethod = compiler.CallOptionMethod
)

var (
	resolveImportPath = compiler.ResolveImportPath
	voidBody          = compiler.VoidBody
	evalConstExpr     = compiler.EvalConstExpr
)

var secHasProjectMarker = compiler.SecHasProjectMarker

var (
	ParseFile                  = compiler.ParseFile
	elemRef                    = compiler.ElemRef
	derefBuiltinArgs           = compiler.DerefBuiltinArgs
	cQuote                     = compiler.CQuote
	externNeedsCompiledBackend = compiler.ExternNeedsCompiledBackend
)

var optWalkAllStmts = compiler.OptWalkAllStmts

const (
	sandboxErrFFI           = compiler.SandboxErrFFI
	nativeSandboxLimitsUnix = compiler.NativeSandboxLimitsUnix
)

var (
	extractSandboxFlags = compiler.ExtractSandboxFlags
	intersectSandbox    = compiler.IntersectSandbox
	sandboxExternName   = compiler.SandboxExternName
)

const (
	nativeSandboxLimitsWindows = compiler.NativeSandboxLimitsWindows
	nativeSandboxWatchdog      = compiler.NativeSandboxWatchdog
)

var (
	CompileProgram            = compiler.CompileProgram
	NewInterpreter            = compiler.NewInterpreter
	RunCompiledProgram        = compiler.RunCompiledProgram
	RunCompiledProgramSandbox = compiler.RunCompiledProgramSandbox
	toInt                     = compiler.ToInt
	vantaStr                  = compiler.VantaStr
	validateConstBody         = compiler.ValidateConstBody
)

var cmdDebug = compiler.CmdDebug

var (
	fileDirOf        = compiler.FileDirOf
	formatErr        = compiler.FormatErr
	formatErrInner   = compiler.FormatErrInner
	FormatDiagnostic = compiler.FormatDiagnostic
	parseErrorLoc    = compiler.ParseErrorLoc
)

var (
	didYouMeanScope = compiler.DidYouMeanScope
	didYouMean      = compiler.DidYouMean
	cptrMethodType  = compiler.CptrMethodType
)

type ffiIntType = compiler.FFIIntType

var (
	ffiIntTypes = compiler.FFIIntTypes
	tCPtr       = compiler.TCPtr
	levenshtein = compiler.Levenshtein
)

var (
	ffiFloatTypes  = compiler.FFIFloatTypes
	ffiStringTypes = compiler.FFIStringTypes
	cHandleType    = compiler.CHandleType
)

var isIdentByte = compiler.IsIdentByte

var importAlias = compiler.ImportAlias

type Checker = compiler.Checker
type VerifyInfo = compiler.VerifyInfo
type ProofObligation = compiler.ProofObligation
type ProofSummary = compiler.ProofSummary
type sym = compiler.Sym
type scope = compiler.Scope
type structInfo = compiler.StructInfo
type enumInfo = compiler.EnumInfo

var (
	CheckProgram    = compiler.CheckProgram
	CheckAndCollect = compiler.CheckAndCollect
)

var (
	builtinCheckSigs   = compiler.BuiltinCheckSigs
	stdlibModuleType   = compiler.StdlibModuleType
	rootVarOf          = compiler.RootVarOf
	mutatingMethods    = compiler.MutatingMethods
	builtinMutates     = compiler.BuiltinMutates
	builtinMemberNames = compiler.BuiltinMemberNames
)

var (
	RunVMProgramSandbox = compiler.RunVMProgramSandbox
	ProofSummaryJSON    = compiler.ProofSummaryJSON
	parseSandboxArg     = compiler.ParseSandboxArg
)

type exitError = compiler.ExitError
type ctlExit = compiler.CtlExit

var CheckProgramSeeded = compiler.CheckProgramSeeded

type ctlReturn = compiler.CtlReturn

var (
	rtErr                = compiler.RtErr
	ProofObligationsJSON = compiler.ProofObligationsJSON
	substTypeVars        = compiler.SubstTypeVars
)

var sandboxRlimitsC = compiler.SandboxRlimitsC

var substTypeVarsDeep = compiler.SubstTypeVarsDeep

var walkFnBody = compiler.WalkFnBody

type lineReader = compiler.LineReader

var NewVM = compiler.NewVM

var vmObj = compiler.VmObj

var aliasForImport = compiler.AliasForImport

var hasTypeVar = compiler.HasTypeVar

var (
	listMethods   = compiler.ListMethods
	stringMethods = compiler.StringMethods
	mapMethods    = compiler.MapMethods
	optionMethods = compiler.OptionMethods
)

var (
	resultMethods   = compiler.ResultMethods
	fiberMethods    = compiler.FiberMethods
	collectPatBinds = compiler.CollectPatBinds
	bindTypeVars    = compiler.BindTypeVars
	isPlaceExpr     = compiler.IsPlaceExpr
)

type astWalker = compiler.AstWalker

const (
	sandboxErrWrite   = compiler.SandboxErrWrite
	sandboxErrProc    = compiler.SandboxErrProc
	sandboxErrNetwork = compiler.SandboxErrNetwork
)

const (
	sandboxErrTime   = compiler.SandboxErrTime
	sandboxErrMemory = compiler.SandboxErrMemory
)

var RunVMProgram = compiler.RunVMProgram

const (
	ProofKindBounds   = compiler.ProofKindBounds
	ProofStatusProven = compiler.ProofStatusProven
)

var (
	secHTTPMaxBody = compiler.SecHTTPMaxBody
	httpDoRequest  = compiler.HTTPDoRequest
	httpListenMod  = compiler.HTTPListenMod
	secHTTPClient  = compiler.SecHTTPClient
)

const (
	ProofDerivContractEnsures  = compiler.ProofDerivContractEnsures
	ProofDerivContractRequires = compiler.ProofDerivContractRequires
	ProofDerivInterval         = compiler.ProofDerivInterval
	ProofDerivLoopCounter      = compiler.ProofDerivLoopCounter
	ProofDerivUnknown          = compiler.ProofDerivUnknown
	ProofKindContract          = compiler.ProofKindContract
	ProofKindOverflow          = compiler.ProofKindOverflow
	ProofKindShift             = compiler.ProofKindShift
	ProofStatusUnknown         = compiler.ProofStatusUnknown
	ProofStatusViolated        = compiler.ProofStatusViolated
)

const OpPopHandler = compiler.OpPopHandler

var (
	ProofObligationJSON = compiler.ProofObligationJSON
	SetBoundsOracle     = compiler.SetBoundsOracle
	unwrapRef           = compiler.UnwrapRef
)

var SetSecHTTPMaxBody = compiler.SetSecHTTPMaxBody
