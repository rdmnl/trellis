package checks

// The layers rule 1 knows.
const (
	layerDomain   = "domain"
	layerApp      = "app"
	layerAdapter  = "adapter"
	layerContract = "contract"
	layerAssembly = "assembly"
	layerKernel   = "kernel"
	layerPlatform = "platform"
	layerWire     = "wire"
	layerRoot     = "root"
	layerCmd      = "cmd"
)

// mayImport is rule 1's table: the layers each layer may import.
var mayImport = map[string][]string{
	layerDomain:   {layerDomain, layerContract, layerKernel},
	layerApp:      {layerDomain, layerApp, layerContract, layerKernel},
	layerAdapter:  {layerDomain, layerApp, layerPlatform, layerWire, layerContract, layerKernel},
	layerContract: {layerKernel},
	layerAssembly: {layerDomain, layerApp, layerAdapter, layerContract, layerPlatform, layerWire, layerKernel},
	layerKernel:   {layerKernel},
	layerPlatform: {layerPlatform, layerWire, layerKernel},
	layerWire:     {layerWire, layerKernel},
	layerRoot:     {layerContract, layerAssembly, layerPlatform, layerWire, layerKernel, layerRoot},
	layerCmd:      {layerRoot},
}

// builtinLayers are given without a Layers entry.
var builtinLayers = map[string]bool{layerCmd: true, layerContract: true, layerAssembly: true}
