package checks

import "github.com/rdmnl/trellis/archtest/engine"

// The engine's types, under the names the checks use.
type (
	Repo       = engine.Repo
	Package    = engine.Package
	File       = engine.File
	ImportSpec = engine.ImportSpec
	Violation  = engine.Violation

	Tables       = engine.Tables
	Layer        = engine.Layer
	Module       = engine.Module
	Library      = engine.Library
	Build        = engine.Build
	Constructor  = engine.Constructor
	ConfigReader = engine.ConfigReader
	Exit         = engine.Exit
	Panic        = engine.Panic
	Global       = engine.Global
	Setter       = engine.Setter
	Goroutine    = engine.Goroutine
	Generator    = engine.Generator
	TestFile     = engine.TestFile
	Restricted   = engine.Restricted
)
