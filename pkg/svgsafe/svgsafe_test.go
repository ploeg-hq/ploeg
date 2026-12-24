package svgsafe

import (
	"errors"
	"strings"
	"testing"
)

func TestCheck_AcceptsAStaticDrawing(t *testing.T) {
	svg := `<?xml version="1.0" encoding="UTF-8"?>
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="400" height="200">
  <title xml:lang="en">Summary</title>
  <text xml:space="preserve" aria-label="C:\reports">a  b</text>
  <style>.a { fill: url(#g); font-family: sans-serif; }</style>
  <defs><linearGradient id="g"><stop offset="0" stop-color="#000"/></linearGradient>
    <filter id="f"><feGaussianBlur stdDeviation="2"/></filter></defs>
  <g class="a" filter="url(#f)"><rect width="400" height="200" rx="8"/><text x="10" y="20">Merged <tspan>today</tspan></text></g>
  <use xlink:href="#g"/>
  <image href="data:image/png;base64,iVBORw0KGgo=" width="1" height="1"/>
</svg>`
	if err := Check([]byte(svg)); err != nil {
		t.Fatal(err)
	}
}

func TestCheck_RefusesAnythingActiveOrExternal(t *testing.T) {
	ns := `xmlns="http://www.w3.org/2000/svg"`
	for name, svg := range map[string]string{
		"script":                               `<svg ` + ns + `><script>alert(1)</script></svg>`,
		"event handler":                        `<svg ` + ns + ` onload="alert(1)"/>`,
		"handler any case":                     `<svg ` + ns + `><rect OnClick="x()"/></svg>`,
		"foreignObject":                        `<svg ` + ns + `><foreignObject><div/></foreignObject></svg>`,
		"anchor":                               `<svg ` + ns + `><a href="#x"><rect/></a></svg>`,
		"external href":                        `<svg ` + ns + `><image href="https://evil.example/x.png"/></svg>`,
		"svg data href":                        `<svg ` + ns + `><image href="data:image/svg+xml;base64,PHN2Zz4="/></svg>`,
		"javascript url":                       `<svg ` + ns + `><use href="java&#x09;script:alert(1)"/></svg>`,
		"external css url":                     `<svg ` + ns + `><style>rect { fill: url(https://evil.example/a) }</style></svg>`,
		"css import":                           `<svg ` + ns + `><style>@import "x.css";</style></svg>`,
		"style attr url":                       `<svg ` + ns + `><rect style="background:url('//evil.example')"/></svg>`,
		"external fill url":                    `<svg ` + ns + `><rect fill="url(other.svg#g)"/></svg>`,
		"foreign element with an allowed name": `<svg ` + ns + ` xmlns:h="http://www.w3.org/1999/xhtml"><h:style>rect{}</h:style></svg>`,
		"undeclared prefix":                    `<svg ` + ns + `><h:image href="#x"/></svg>`,
		"root outside the namespace":           `<svg/>`,
		"nested default namespace":             `<svg ` + ns + `><g xmlns="http://www.w3.org/1999/xhtml"/></svg>`,
		"foreign attribute":                    `<svg ` + ns + ` xmlns:h="http://www.w3.org/1999/xhtml"><rect h:id="x"/></svg>`,
		"xml base":                             `<svg ` + ns + ` xml:base="https://evil.example/"><use href="#a"/></svg>`,
		"escaped url in a style element":       `<svg ` + ns + `><style>rect{fill:\75rl(https://evil.example/a)}</style></svg>`,
		"escaped import":                       `<svg ` + ns + `><style>@\69mport "https://evil.example/a.css";</style></svg>`,
		"escaped url in a style attribute":     `<svg ` + ns + `><rect style="fill:u\72l(https://evil.example/a)"/></svg>`,
		"escaped url in a fill":                `<svg ` + ns + `><rect fill="u\72 l(https://evil.example/a)"/></svg>`,
		"import split by a comment":            `<svg ` + ns + `><style>@imp<!-- -->ort "https://evil.example/a.css";</style></svg>`,
		"import split by CDATA":                `<svg ` + ns + `><style>@imp<![CDATA[ort "https://evil.example/a.css";]]></style></svg>`,
		"import after a nested element":        `<svg ` + ns + `><style><title/>@import "https://evil.example/a.css";</style></svg>`,
		"image-set":                            `<svg ` + ns + `><rect style="mask-image:image-set('https://evil.example/a.png' 1x)"/></svg>`,
		"doctype":                              `<!DOCTYPE svg [<!ENTITY x "y">]><svg ` + ns + `/>`,
		"processing":                           `<?xml-stylesheet href="x.css"?><svg ` + ns + `/>`,
		"not svg root":                         `<html/>`,
		"two roots":                            `<svg ` + ns + `/><svg ` + ns + `/>`,
		"malformed":                            `<svg ` + ns + `><rect></svg>`,
		"empty":                                ``,
		"too large":                            `<svg ` + ns + `>` + strings.Repeat(" ", MaxBytes) + `</svg>`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := Check([]byte(svg)); !errors.Is(err, ErrUnsafe) {
				t.Fatalf("Check = %v; want ErrUnsafe", err)
			}
		})
	}
}
