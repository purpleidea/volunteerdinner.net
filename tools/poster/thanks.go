package main

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type thankYouCopy struct {
	Title, Message, Sponsors, Turkeys, Help string
	IndividualDonors                        string
}

type thankYouData struct {
	Count           int
	Thermometer     string
	Logos           []string
	IndividualTotal string
	Copy            struct {
		En, Fr thankYouCopy
	}
}

func renderThanks(data posterData, imageRoot, output, preview string) error {
	thanks := data.Thanks
	if data.Year < 2000 || data.URL == "" || data.Email == "" || thanks.Count < 0 || thanks.Thermometer == "" {
		return fmt.Errorf("thank-you poster requires a year, website URL, contact email, tally, and thermometer")
	}
	for _, copy := range []thankYouCopy{thanks.Copy.En, thanks.Copy.Fr} {
		if copy.Title == "" || copy.Message == "" || copy.Sponsors == "" || copy.Turkeys == "" || copy.Help == "" {
			return fmt.Errorf("thank-you poster requires complete copy in both languages")
		}
	}
	pdf, err := startPoster()
	if err != nil {
		return err
	}
	obj := &drawing{pdf: pdf}
	obj.block(fmt.Sprintf("VOLUNTEER DINNER  /  LE DÎNER BÉNÉVOLE  ·  %d", data.Year), "bold", 12, 42, 39, 528)
	left := obj.block(thanks.Copy.En.Title, "bold", 36, 42, 74, 249)
	right := obj.block(thanks.Copy.Fr.Title, "bold", 36, 321, 74, 249)
	y := max(left, right) + 8
	left = obj.block(thanks.Copy.En.Message, "regular", 16, 42, y, 249)
	right = obj.block(thanks.Copy.Fr.Message, "regular", 16, 321, y, 249)
	if max(left, right) > 202 {
		return fmt.Errorf("thank-you text exceeds header space")
	}

	pdf.SetFillColor(244, 232, 214)
	pdf.RectFromUpperLeftWithStyle(42, 214, 528, 211, "F")
	art, err := rasterThermometer(thanks.Thermometer)
	if err != nil {
		return err
	}
	if err := pdf.image(art, 365, 221, 128, 128*266.0/174); err != nil {
		return fmt.Errorf("embed thermometer: %w", err)
	}
	pdf.SetTextColor(166, 63, 39)
	obj.block(strconv.Itoa(thanks.Count), "bold", 78, 76, 224, 270)
	pdf.SetTextColor(37, 75, 62)
	y = obj.block(thanks.Copy.En.Turkeys, "bold", 17, 76, 330, 270)
	y = obj.block(thanks.Copy.Fr.Turkeys, "regular", 17, 76, y+4, 270)
	if y > 413 {
		return fmt.Errorf("turkey tally text exceeds space")
	}

	left = obj.block(thanks.Copy.En.Sponsors, "bold", 18, 42, 445, 249)
	right = obj.block(thanks.Copy.Fr.Sponsors, "bold", 18, 321, 445, 249)
	if err := obj.sponsors(thanks, imageRoot, max(left, right)+12); err != nil {
		return err
	}
	if err := obj.footer(thanks.Copy.En.Help, thanks.Copy.Fr.Help, data.URL, data.Email); err != nil {
		return err
	}
	return finishPoster(pdf, output, preview)
}

func (obj *drawing) sponsors(thanks *thankYouData, root string, y float64) error {
	count := len(thanks.Logos)
	if thanks.IndividualTotal != "" {
		count++
	}
	if count == 0 {
		return nil
	}
	const columns = 4
	const gap = 12.0
	const width = (528 - (columns-1)*gap) / columns
	rows := (count + columns - 1) / columns
	height := min(64, (posterFooterTop-12-y+gap)/float64(rows)-gap)
	if height < 32 {
		return fmt.Errorf("too many sponsor tiles to fit at a readable size")
	}
	pdf := obj.pdf
	tilePosition := func(i int) (float64, float64) {
		return 42 + float64(i%columns)*(width+gap), y + float64(i/columns)*(height+gap)
	}
	for i, logo := range thanks.Logos {
		data, err := os.ReadFile(filepath.Join(root, logo))
		if err != nil {
			return err
		}
		source, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("read sponsor logo %s: %w", logo, err)
		}
		bounds := source.Bounds()
		// gopdf requires 8-bit PNGs. Keep the logo's transparency.
		normalized := image.NewNRGBA(bounds)
		draw.Draw(normalized, bounds, source, bounds.Min, draw.Src)
		var encoded bytes.Buffer
		if err := png.Encode(&encoded, normalized); err != nil {
			return fmt.Errorf("encode sponsor logo %s: %w", logo, err)
		}
		scale := min((width-24)/float64(bounds.Dx()), (height-16)/float64(bounds.Dy()))
		w, h := scale*float64(bounds.Dx()), scale*float64(bounds.Dy())
		x, top := tilePosition(i)
		pdf.SetFillColor(255, 255, 255)
		pdf.RectFromUpperLeftWithStyle(x, top, width, height, "F")
		if err := pdf.image(encoded.Bytes(), x+(width-w)/2, top+(height-h)/2, w, h); err != nil {
			return fmt.Errorf("embed sponsor logo %s: %w", logo, err)
		}
	}
	if thanks.IndividualTotal != "" {
		x, top := tilePosition(len(thanks.Logos))
		pdf.SetFillColor(224, 235, 221)
		pdf.RectFromUpperLeftWithStyle(x, top, width, height, "F")
		const amountSize, labelSize = 14, 9
		const amountRowHeight = 20
		const textHeight = amountRowHeight + 2*labelSize*1.3
		pdf.SetTextColor(37, 75, 62)
		start := top + (height-textHeight)/2
		drawDonorFigures(pdf, x+25, start)
		if obj.block(thanks.IndividualTotal, "bold", amountSize, x+46, start+1, width-54) > start+amountRowHeight {
			return fmt.Errorf("donation total exceeds sponsor tile space")
		}
		line := obj.block(thanks.Copy.En.IndividualDonors, "regular", labelSize, x+10, start+amountRowHeight, width-20)
		line = obj.block(thanks.Copy.Fr.IndividualDonors, "regular", labelSize, x+10, line, width-20)
		if line > top+height {
			return fmt.Errorf("individual donor text exceeds sponsor tile space")
		}
	}
	return obj.err
}

func drawDonorFigures(pdf *surface, x, y float64) {
	pdf.SetStrokeColor(37, 75, 62)
	pdf.SetLineWidth(1.3)
	for _, offset := range []struct{ x, y float64 }{{-11, 2}, {11, 2}, {0, 0}} {
		cx, top := x+offset.x, y+offset.y
		pdf.Oval(cx-1.9, top+2, cx+1.9, top+5.8)
		pdf.Curve(cx-4.7, top+3.5, cx-4, top+10, cx+4, top+10, cx+4.7, top+3.5, "D")
		pdf.Line(cx, top+8.4, cx, top+13)
		pdf.Line(cx, top+13, cx-2.7, top+17)
		pdf.Line(cx, top+13, cx+2.7, top+17)
	}
}

func rasterThermometer(svg string) ([]byte, error) {
	// ImageMagick's internal SVG renderer can turn gradient fills black.
	// https://github.com/ImageMagick/ImageMagick/issues/9093
	// Once CI has a build with the fix (included in 7.1.2-36), restore
	// ImageMagick in the workflow and update the README. Use this command
	// and verify that the liquid and splash retain their red gradient:
	// magick -background none -density 288 svg:- PNG32:-
	cmd := exec.Command("rsvg-convert", "--zoom", "3")
	cmd.Stdin = strings.NewReader(svg)
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("render thermometer with rsvg-convert: %w", err)
	}
	return data, nil
}
