package contract

import (
	"slices"
	"strconv"
	"testing"
)

// The clinical table lists the samples without a value last in both
// directions, for a text attribute as for a NUMBER attribute. In Java the left
// join of the sort data fills a missing text with the empty string, which NULLS
// LAST does not move, so those samples come first in ascending order.
func TestContractClinicalDataTableMissingStringValue(t *testing.T) {
	requireAPI(t)
	// textValues returns the values of an attribute on a table page, sorted.
	textValues := func(page map[string][]map[string]any, attr string) []string {
		var out []string
		for _, cells := range page {
			for _, c := range cells {
				if c["clinicalAttributeId"] == attr {
					out = append(out, c["value"].(string))
				}
			}
		}
		slices.Sort(out)
		return out
	}
	all := clinicalTable(t, "pageSize=10000&sortBy=sampleId")
	for _, attr := range []string{"SUBTYPE", "OS_STATUS"} { // a sample and a patient attribute
		values := textValues(all, attr)
		if len(values) < 2 || len(values) == len(all) {
			t.Fatalf("%s: want a value on some of the %d samples, got %d", attr, len(all), len(values))
		}
		for direction, firstTwo := range map[string][]string{"ASC": values[:2], "DESC": values[len(values)-2:]} {
			t.Run(attr+" "+direction, func(t *testing.T) {
				order := "&sortBy=" + attr + "&direction=" + direction
				wantEq(t, textValues(clinicalTable(t, "pageSize=2"+order), attr), firstTwo)
				// A page as long as the number of values holds exactly the samples with one.
				page := clinicalTable(t, "pageSize="+strconv.Itoa(len(values))+order)
				if n := len(textValues(page, attr)); n != len(values) {
					t.Errorf("%d of the first %d samples have a value", n, len(values))
				}
			})
		}
	}
}
