package assets

import _ "embed"

//go:embed seol-logo.svg
var LogoSVG []byte

//go:embed seol-icon.svg
var IconSVG []byte

//go:embed favicon.ico
var FaviconICO []byte

//go:embed landing.js
var LandingJS []byte

//go:embed markdown.css
var MarkdownCSS string

//go:embed landing.css
var LandingCSS string

//go:embed landing-stamp.svg
var LandingStampSVG string
