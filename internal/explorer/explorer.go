package explorer

import (
	_ "embed"
	"encoding/base64"
	"html/template"
	"io"
)

//go:embed explorer.html
var page string

//go:embed explorer.css
var stylesheet string

var document = template.Must(template.New("explorer").Parse(page))

func Render(out io.Writer, incident []byte) error {
	return document.Execute(out, struct {
		Styles template.CSS
		Data   string
	}{Styles: template.CSS(stylesheet), Data: base64.StdEncoding.EncodeToString(incident)})
}
