package transcript

import "testing"

func TestAlike(t *testing.T) {
	// How a model without words might hear them.
	units := []Paragraph{
		{Start: 0, Text: "helou evribadi welkem bek tu dhe kichen"},
		{Start: 10, Text: "tudei wi mek a choklit keik widh wolnats"},
		{Start: 20, Text: "farst prihit yor oven tu wan eiti"},
		{Start: 30, Text: "dhen miks dhe flauer dhe shuger end dhe egz"},
		{Start: 40, Text: "por it inte e greest pen end beik fore forti minits"},
		{Start: 50, Text: "dont foget tu supskraib"},
	}
	for query, want := range map[string]float64{
		"chocolate cake": 10, "walnuts": 10, "preheat": 20, "sugar": 30, "forty minutes": 40, "subscribe": 50,
		"kitchen": 0, "database|subscribe": 50,
	} {
		found, count, _ := Alike(units, query, 1000)
		if count == 0 || len(found) == 0 || found[0].At != want {
			t.Errorf("%q: %d found, %+v, want the one at %v", query, count, found, want)
		}
	}
	for _, query := range []string{"motorcycle", "kubernetes", "algebra", "piano concerto", "a", "xylophone"} {
		if found, count, _ := Alike(units, query, 1000); count != 0 {
			t.Errorf("%q: found %+v", query, found)
		}
	}
}
