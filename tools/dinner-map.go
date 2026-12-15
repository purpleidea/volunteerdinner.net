package main

import (
	"encoding/base64"
	"encoding/xml"
	"flag"
	"fmt"
	"html"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	width, height = 1320, 660
	mapTop        = -60 // Extend the crop north without moving Sherbrooke relative to the bottom.
	south, west   = 45.4551, -73.644
	north, east   = 45.46135, -73.6358
)

type point struct{ x, y float64 }

func project(lat, lon float64) point {
	const originLat, originLon = 45.4577, -73.639
	const pixelsPerDegree = 240000
	x := (lon - originLon) * math.Cos(originLat*math.Pi/180) * pixelsPerDegree
	y := (originLat - lat) * pixelsPerDegree
	// Align the map with Sherbrooke Street, with Montreal north at the top.
	sin, cos := math.Sincos(52 * math.Pi / 180)
	return point{width/2 + cos*x - sin*y, 464 + sin*x + cos*y}
}

type tag struct {
	Key   string `xml:"k,attr"`
	Value string `xml:"v,attr"`
}

type node struct {
	ID   int64   `xml:"id,attr"`
	Lat  float64 `xml:"lat,attr"`
	Lon  float64 `xml:"lon,attr"`
	Tags []tag   `xml:"tag"`
}

type way struct {
	Nodes []struct {
		Ref int64 `xml:"ref,attr"`
	} `xml:"nd"`
	Tags []tag `xml:"tag"`
}

type extract struct {
	XMLName xml.Name `xml:"osm"`
	Nodes   []node   `xml:"node"`
	Ways    []way    `xml:"way"`
	Remark  string   `xml:"remark"`
}

func openData(input string) (io.ReadCloser, error) {
	if input != "" {
		return os.Open(input)
	}

	endpoint := fmt.Sprintf("https://api.openstreetmap.org/api/0.6/map?bbox=%g,%g,%g,%g", west, south, east, north)
	request, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "VolunteerDinnerMap/1.0 (+https://volunteerdinner.net/contact/)")
	request.Header.Set("Referer", "https://volunteerdinner.net/dinner/")
	client := http.Client{Timeout: time.Minute}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("OpenStreetMap returned %s", response.Status)
	}
	return response.Body, nil
}

func tagValue(tags []tag, key string) string {
	for _, item := range tags {
		if item.Key == key {
			return item.Value
		}
	}
	return ""
}

type features struct {
	busStops map[string]point
	library  point
}

func basemap(data extract) (string, features, error) {
	var grounds, buildings, paths, roads, crossings strings.Builder
	landmarks := features{busStops: make(map[string]point)}
	positions := make(map[int64]point, len(data.Nodes))
	for _, node := range data.Nodes {
		position := project(node.Lat, node.Lon)
		positions[node.ID] = position
		if tagValue(node.Tags, "highway") == "bus_stop" && tagValue(node.Tags, "network") == "STM" {
			landmarks.busStops[tagValue(node.Tags, "ref")] = position
		}
		if tagValue(node.Tags, "name") == "Vanier Library (VL)" {
			landmarks.library = position
		}
	}
	if landmarks.library == (point{}) {
		return "", features{}, fmt.Errorf("OSM extract is missing Vanier Library")
	}

	for _, way := range data.Ways {
		if len(way.Nodes) < 2 {
			continue
		}
		var points strings.Builder
		for _, node := range way.Nodes {
			position, ok := positions[node.Ref]
			if !ok {
				points.Reset()
				break
			}
			fmt.Fprintf(&points, "%.1f,%.1f ", position.x, position.y)
		}
		if points.Len() == 0 {
			continue
		}

		closed := way.Nodes[0].Ref == way.Nodes[len(way.Nodes)-1].Ref
		building := tagValue(way.Tags, "building")
		highway := tagValue(way.Tags, "highway")
		name := tagValue(way.Tags, "name")
		landuse := tagValue(way.Tags, "landuse")
		leisure := tagValue(way.Tags, "leisure")
		footway := tagValue(way.Tags, "footway")
		switch {
		case closed && building != "":
			fill, stroke := "#e2ded3", "#c7c1b3"
			if name == "Student Centre (SC)" {
				fill, stroke = "#bfd8f4", "#779cc7"
			}
			fmt.Fprintf(&buildings, `<polygon points="%s" fill="%s" stroke="%s" stroke-width="1.5"/>`, points.String(), fill, stroke)
		case closed && tagValue(way.Tags, "amenity") == "parking":
			fmt.Fprintf(&grounds, `<polygon points="%s" fill="#e8e7e2"/>`, points.String())
		case closed && (landuse == "grass" || landuse == "recreation_ground" || leisure == "pitch" || leisure == "park" || leisure == "garden"):
			fmt.Fprintf(&grounds, `<polygon points="%s" fill="#dce8ce"/>`, points.String())
		case highway == "footway" || highway == "path" || highway == "pedestrian" || highway == "steps" || highway == "cycleway":
			if footway == "crossing" {
				fmt.Fprintf(&crossings, `<polyline points="%s" stroke="#8d8877" stroke-width="3" stroke-dasharray="3 4"/>`, points.String())
			} else {
				fmt.Fprintf(&paths, `<polyline points="%s" stroke="#a8a18e" stroke-width="2" stroke-dasharray="3 4"/>`, points.String())
			}
		case highway == "secondary":
			fmt.Fprintf(&roads, `<polyline points="%s" stroke="#f5dba0" stroke-width="22"/>`, points.String())
		case highway == "tertiary" || highway == "residential" || highway == "unclassified" || highway == "service" || highway == "living_street":
			fmt.Fprintf(&roads, `<polyline points="%s" stroke="#fff" stroke-width="11"/>`, points.String())
		}
	}
	if buildings.Len() == 0 || roads.Len() == 0 {
		return "", features{}, fmt.Errorf("OSM extract is missing street or building geometry")
	}
	return grounds.String() + `<g fill="none" stroke-linecap="round" stroke-linejoin="round">` +
		roads.String() + paths.String() + crossings.String() + `</g>` + buildings.String(), landmarks, nil
}

func arrow(svg *strings.Builder, from, tip point, size float64, color string) {
	length := math.Hypot(tip.x-from.x, tip.y-from.y)
	dx, dy := (tip.x-from.x)/length, (tip.y-from.y)/length
	base := point{tip.x - size*dx, tip.y - size*dy}
	line := fmt.Sprintf(`M %.1f %.1f L %.1f %.1f`, from.x, from.y, base.x, base.y)
	head := fmt.Sprintf(`%.1f,%.1f %.1f,%.1f %.1f,%.1f`, tip.x, tip.y,
		base.x-size*.52*dy, base.y+size*.52*dx, base.x+size*.52*dy, base.y-size*.52*dx)
	fmt.Fprintf(svg, `<path d="%s" stroke="white" stroke-width="%.1f" stroke-linecap="round"/><polygon points="%s" fill="white" stroke="white" stroke-width="5" stroke-linejoin="round"/>`, line, size*.36+5, head)
	fmt.Fprintf(svg, `<path d="%s" stroke="%s" stroke-width="%.1f" stroke-linecap="round"/><polygon points="%s" fill="%s"/>`, line, color, size*.36, head, color)
}

func callout(svg *strings.Builder, x, y, width int, color, title, detail string) {
	fmt.Fprintf(svg, `<rect x="%d" y="%d" width="%d" height="60" rx="9" fill="%s" stroke="white" stroke-width="2"/>`, x, y, width, color)
	fmt.Fprintf(svg, `<text x="%d" y="%d" text-anchor="middle" font-size="24" font-weight="bold" fill="white">%s</text>`, x+width/2, y+26, html.EscapeString(title))
	fmt.Fprintf(svg, `<text x="%d" y="%d" text-anchor="middle" font-size="18" fill="white">%s</text>`, x+width/2, y+48, html.EscapeString(detail))
}

func street(svg *strings.Builder, x, y, angle, size int, name string) {
	fmt.Fprintf(svg, `<g transform="translate(%d %d) rotate(%d)" font-size="%d" font-weight="bold" text-anchor="middle"><text stroke="#faf7ef" stroke-width="5" stroke-linejoin="round">%s</text><text fill="#4b493e">%s</text></g>`, x, y, angle, size, html.EscapeString(name), html.EscapeString(name))
}

type labels struct {
	language, entrance, venue, west, east, westDestination, eastDestination, library, sherbrooke, broadway string
	walkingRoute, drivingRoute                                                                             string
}

func busCallouts(svg *strings.Builder, stops map[string]point, copy labels) error {
	const transitGreen = "#254b3e"
	for _, stop := range []struct {
		ref, routes, direction, detail string
		x, y, width                    int
		arrowStart                     point
	}{
		// West Broadway / de Terrebonne and West Broadway / Sherbrooke.
		{"50717", "51", copy.west, "", 101, -48, 94, point{189, -28}},
		{"50716", "51", copy.east, "", 291, 11, 94, point{296, 30}},
		{"50764", "51", copy.west, "", 157, 405, 94, point{246, 423}},
		{"50766", "51", copy.east, "", 350, 351, 94, point{355, 369}},
		// Sherbrooke / West Broadway.
		{"50763", "105 / 162", copy.west, "", 366, 412, 141, point{371, 433}},
		{"50765", "105 / 162", copy.east, "", 345, 526, 141, point{350, 532}},
		// Campus Loyola, the closest stop on Sherbrooke.
		{"53806", "105 / 162", copy.west, copy.westDestination, 462, 370, 231, point{677, 408}},
		{"50831", "105 / 162", copy.east, copy.eastDestination, 728, 520, 186, point{733, 535}},
		// Sherbrooke / Coronation and de Monkland / Coronation.
		{"50854", "105", copy.west, "", 1091, 481, 110, point{1198, 495}},
		{"50855", "105 / 162", copy.east, "", 1174, 542, 137, point{1219, 546}},
		{"54015", "162", copy.west, "", 1178, 366, 111, point{1260, 388}},
	} {
		tip, ok := stops[stop.ref]
		if !ok {
			return fmt.Errorf("OSM extract is missing STM bus stop %s", stop.ref)
		}
		arrow(svg, stop.arrowStart, tip, 10, transitGreen)
		height := 26
		if stop.detail != "" {
			height = 43
		}
		fmt.Fprintf(svg, `<rect x="%d" y="%d" width="%d" height="%d" rx="6" fill="%s" stroke="white" stroke-width="2"/>`, stop.x, stop.y, stop.width, height, transitGreen)
		center := stop.x + stop.width/2
		fmt.Fprintf(svg, `<text x="%d" y="%d" text-anchor="middle" font-size="16" font-weight="bold" fill="white">%s %s</text>`, center, stop.y+18, stop.routes, stop.direction)
		if stop.detail != "" {
			fmt.Fprintf(svg, `<text x="%d" y="%d" text-anchor="middle" font-size="13" fill="white">105 · %s</text>`, center, stop.y+35, html.EscapeString(stop.detail))
		}
	}
	return nil
}

func render(mapSVG, logo string, landmarks features, copy labels) (string, error) {
	const entranceBlue = "#0755b5"
	const walkingGreen = "#247b42"
	const drivingRed = "#b52d32"
	var svg strings.Builder
	fmt.Fprintf(&svg, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 %d %d %d" font-family="DejaVu Sans, sans-serif"><rect y="%d" width="100%%" height="100%%" fill="#f5f3ea"/>`, width, height, mapTop, width, height, mapTop)
	svg.WriteString(mapSVG)
	svg.WriteString(`<g fill="none" stroke-width="4" stroke-linecap="round" stroke-dasharray="0.1 8">`)
	// Drivers can approach the East Parking turn from either end of West Broadway.
	fmt.Fprintf(&svg, `<g stroke="%[1]s">
		<circle cx="250" cy="86" r="2" fill="%[1]s" stroke="none"/>
		<polyline points="248.7,78 244,49"/>
		<polyline points="251.4,94 254,108"/>
		<polyline points="258,84.6 267,83 295,78 360,65 412,56
			470,45 539,34 624,19 723,4 791,-6 872,-19 875,-1 887,84"/>
	</g>`, drivingRed)
	fmt.Fprintf(&svg, `<g stroke="%s">`, walkingGreen)
	// Keep the walk on the south side of Refectory Road beside the driving route.
	svg.WriteString(`<polyline points="329,451 324,442 310,349 309,343 308,336 303,305 269,97 273,90
		298,86 360,73 414,64 472,53 541,42 626,27 725,12 793,2 846,-7
		834,6 842,53 851,109 861,172 861,186"/>`)
	// The upper pedestrian approach follows the east side of the lot.
	svg.WriteString(`<polyline points="934,-58 930,-37 890,-26 882,-22 884,-2 895,64
		906,150 901,170 880,179 876,193"/>`)
	// The two bus stops join the same campus walk via the marked crossing.
	svg.WriteString(`<polyline points="622,484 637,485 637,466 638,447 659,448 672,448
		653,409 759,371 799,364 848,355 838,286 827,211 861,186"/>`)
	svg.WriteString(`<polyline points="697,448 672,448"/>`)
	entrance := project(45.459105, -73.639477)
	fmt.Fprintf(&svg, `<polyline points="861,186 %.1f,%.1f"/></g></g>`, entrance.x, entrance.y)
	for _, road := range []struct {
		x, y, angle int
		en, fr      string
	}{
		{148, 43, -9, "de Terrebonne St.", "Rue de Terrebonne"},
		{103, 330, 81, "Westmore Ave.", "Av. Westmore"},
		{610, 56, -9, "Refectory Road", "Refectory Road"},
		{834, 303, 81, "Library Road", "Library Road"},
		{1080, 220, 81, "Belmore Ave.", "Av. Belmore"},
		{1206, 228, 81, "Coronation Ave.", "Av. Coronation"},
		{1220, 455, -8, "de Monkland Ave.", "Av. de Monkland"},
	} {
		name := road.en
		if copy.language == "fr" {
			name = road.fr
		}
		street(&svg, road.x, road.y, road.angle, 18, name)
	}
	street(&svg, 985, 482, 2, 24, copy.sherbrooke)
	street(&svg, 270, 251, 81, 24, copy.broadway)
	fmt.Fprintf(&svg, `<circle cx="%.1f" cy="%.1f" r="5" fill="#4b493e" stroke="white" stroke-width="2"/>`, landmarks.library.x, landmarks.library.y)
	street(&svg, int(landmarks.library.x), int(landmarks.library.y)-14, 0, 24, copy.library)
	fmt.Fprintf(&svg, `<circle cx="918" cy="221" r="21" fill="white"/>
		<image xmlns:xlink="http://www.w3.org/1999/xlink" x="898" y="201" width="40" height="40" xlink:href="data:image/svg+xml;base64,%s"/>`, logo)
	arrow(&svg, point{828, 158}, entrance, 26, entranceBlue)
	if err := busCallouts(&svg, landmarks.busStops, copy); err != nil {
		return "", err
	}
	callout(&svg, 447, 112, 394, entranceBlue, copy.entrance, copy.venue)
	// Mark East Parking with a car pictogram.
	svg.WriteString(`<g transform="translate(876 100)">
		<rect x="-17" y="-17" width="34" height="34" rx="6" fill="#304468" stroke="white" stroke-width="2"/>
		<path d="M-10 4V-1L-7-7H7L10-1V4H8V7H5V4H-5V7H-8V4Z" fill="white"/>
		<path d="M-6-2L-4-5H4L6-2Z" fill="#304468"/>
	</g>`)
	fmt.Fprintf(&svg, `<g transform="translate(32 500)">
		<rect width="218" height="65" rx="8" fill="#fffdf8" stroke="#c7c1b3"/>
		<g fill="none" stroke-width="4" stroke-linecap="round" stroke-dasharray="0.1 8">
			<path d="M14 20H45" stroke="%s"/>
			<path d="M14 45H45" stroke="%s"/>
		</g>
		<g font-size="18" font-weight="bold" fill="#4b493e">
			<text x="57" y="26">%s</text>
			<text x="57" y="51">%s</text>
		</g>
	</g>`, walkingGreen, drivingRed, html.EscapeString(copy.walkingRoute), html.EscapeString(copy.drivingRoute))
	// Small illustrations in the margins away from the routes and labels.
	svg.WriteString(`<g transform="translate(44 117)">
		<g stroke="#795845" stroke-width="0.9">
			<ellipse cy="-6" rx="5.5" ry="12" transform="rotate(-58 0 8)" fill="#bd8562"/>
			<ellipse cy="-6" rx="5.5" ry="12" transform="rotate(-29 0 8)" fill="#d7a65f"/>
			<ellipse cy="-6" rx="5.5" ry="12" transform="rotate(58 0 8)" fill="#bd8562"/>
			<ellipse cy="-6" rx="5.5" ry="12" transform="rotate(29 0 8)" fill="#d7a65f"/>
			<ellipse cy="-6" rx="5.5" ry="12" fill="#ca9274"/>
		</g>
		<path d="M-3 13v4h-3m9-4v4h3" fill="none" stroke="#795845" stroke-width="1.4" stroke-linecap="round"/>
		<ellipse cy="8" rx="8" ry="7" fill="#795845"/>
		<circle cy="-1" r="5.5" fill="#795845"/>
		<path d="M-4 3Q0 5 5 3L7 9l-3 1-2-4Q-1 7-4 5Z" fill="#92687e"/>
		<path d="M3 0h5L4 3Z" fill="#e4b76e"/>
		<circle cx="2" cy="-2" r="1" fill="#fffdf8"/>
	</g>`)
	const turkeyTrack = "M0 8V0m0 0-7-5m7 5V-9m0 9 7-6"
	const dashedHeart = "M0 11C-6 6-15 2-15-5c0-8 10-9 15-2 5-7 15-6 15 2C15 2 6 6 0 11Z"
	fmt.Fprintf(&svg, `<g fill="none" stroke="#a47a5d" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
		<path transform="translate(43 398) rotate(-14) scale(.85)" d="%[1]s"/>
		<path transform="translate(39 379) rotate(9) scale(.85)" d="%[1]s"/>
		<path transform="translate(47 361) rotate(25) scale(.85)" d="%[1]s"/>
	</g>
	<g fill="none" stroke="#92687e" stroke-width="2" stroke-dasharray="2 4" stroke-linecap="round">
		<path transform="translate(1255 64) rotate(-10)" d="%[2]s"/>
		<path transform="translate(1280 43) rotate(10) scale(.7)" d="%[2]s"/>
		<path transform="translate(1300 70) rotate(16) scale(.78)" d="%[2]s"/>
	</g>`, turkeyTrack, dashedHeart)
	// Leave a blank strip below the map for attribution.
	fmt.Fprintf(&svg, `<rect x="0" y="%d" width="%d" height="21" fill="#f5f3ea"/></svg>`, mapTop+height-21, width)
	return svg.String(), nil
}

func run(input, output string) error {
	logoSVG, err := os.ReadFile("static/images/plate.svg")
	if err != nil {
		return err
	}
	logo := base64.StdEncoding.EncodeToString(logoSVG)
	source, err := openData(input)
	if err != nil {
		return err
	}
	defer source.Close()
	var data extract
	if err := xml.NewDecoder(source).Decode(&data); err != nil {
		return err
	}
	if data.Remark != "" {
		return fmt.Errorf("OSM extract: %s", data.Remark)
	}
	mapSVG, landmarks, err := basemap(data)
	if err != nil {
		return err
	}
	translations := []labels{
		{language: "en", entrance: "Dinner entrance", venue: "Buzz Dining Hall / Cafeteria (SC building)", west: "West", east: "East", westDestination: "Towards Montreal West", eastDestination: "Towards Vendome", library: "Vanier Library", sherbrooke: "Sherbrooke St. W.", broadway: "West Broadway", walkingRoute: "Walking route", drivingRoute: "Driving route"},
		{language: "fr", entrance: "Entrée du dîner", venue: "Salle à manger / cafétéria Buzz (pavillon SC)", west: "Ouest", east: "Est", westDestination: "Vers la gare Montréal-Ouest", eastDestination: "Vers Vendôme", library: "Bibliothèque Vanier", sherbrooke: "Rue Sherbrooke O.", broadway: "Rue West Broadway", walkingRoute: "Trajet à pied", drivingRoute: "Trajet en voiture"},
	}
	staging, err := os.MkdirTemp(output, ".dinner-map-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	for _, copy := range translations {
		name := "dinner-map-" + copy.language + ".png"
		svg, err := render(mapSVG, logo, landmarks, copy)
		if err != nil {
			return err
		}
		cmd := exec.Command("magick", "-background", "#f5f3ea", "svg:-", "-strip", "PNG24:"+filepath.Join(staging, name))
		cmd.Stdin = strings.NewReader(svg)
		if result, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("render %s: %w: %s", name, err, result)
		}
	}
	for _, copy := range translations {
		name := "dinner-map-" + copy.language + ".png"
		if err := os.Rename(filepath.Join(staging, name), filepath.Join(output, name)); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	input := flag.String("input", "", "Reuse a local OpenStreetMap XML extract")
	output := flag.String("output", "static/images", "Existing output directory for both PNGs")
	flag.Parse()
	if err := run(*input, *output); err != nil {
		log.Fatal(err)
	}
}
