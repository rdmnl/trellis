module example.com/fx

go 1.27.4

replace example.com/acme => ./third_party/acme

replace example.com/other => ./third_party/other

replace example.com/x => ./vendored/x

replace example.com/gone => ./third_party/gone

replace example.com/up => ./third_party/../vendored/x
