# Renders the README demo: vhs .github/assets/demo.tape
# Needs vhs (https://github.com/charmbracelet/vhs), ttyd and ffmpeg.
Output .github/assets/demo.gif

Set Shell bash
Set FontSize 18
Set Width 1200
Set Height 720
Set Theme "Catppuccin Mocha"
Set TypingSpeed 40ms

Hide
Type "rm -rf /tmp/shop && mkdir /tmp/shop && cd /tmp/shop && clear" Enter
Show

Type "go mod init github.com/acme/shop" Enter
Sleep 500ms
Type "go get -tool github.com/rdmnl/trellis/scaffold@latest" Enter
Sleep 6s
Type "go tool scaffold init github.com/acme/shop shop" Enter
Sleep 3s
Type "go tool scaffold module orders" Enter
Sleep 2s
Type "go tool scaffold adapter orders httpapi" Enter
Sleep 2s
Type "go test ./internal/archtest" Enter
Sleep 30s

Type "clear" Enter
Type "# an agent puts an HTTP call in the domain..." Enter
Hide
Type `sed -i 's/^package domain$/package domain\n\nimport "net\/http"\n\nvar _ = http.Get/' internal/modules/orders/internal/domain/domain.go` Enter
Show
Type "go test ./internal/archtest" Enter
Sleep 8s
Sleep 4s
