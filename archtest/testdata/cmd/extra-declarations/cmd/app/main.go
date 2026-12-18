package main

import "example.com/fx/internal/root"

const name = "app"

var version = "dev"

func helper() {}

func main() { root.Main(version) }
