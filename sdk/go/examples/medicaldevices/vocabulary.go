package main

// term is an entry of the IEEE 11073-10101 nomenclature, which medical devices use to
// name things. The number is the partition times 65536 plus the code within it. IEEE has
// the copyright: the README tells what that means here.
//
// The standard is not free, so this has only the few terms that public documents
// show, and nothing else gets a term:
//
//   - IHE Devices Technical Framework, volume 2, revision 11.0, appendices B.8 and E.3
//   - IHE Patient Care Device Technical Framework, volume 3, revision 9.0, tables 3.2-1
//     and 3.5-1
//   - HL7 Terminology 7.0.1, value set devicealert-condition
type term struct {
	Name string `json:"name"`
	Code int64  `json:"code"`
}

// The kinds of devices. IHE volume 2.
var (
	infusionPump  = term{"MDC_DEV_PUMP_INFUS_MDS", 69985}
	syringePump   = term{"MDC_DEV_PUMP_INFUS_SYRINGE_MDS", 70053}
	pulseOximeter = term{"MDC_DEV_ANALY_SAT_O2_MDS", 69641}
)

// What happens to a device.
var (
	lineOccluded       = term{"MDC_EVT_FLUID_LINE_OCCL", 196940}  // IHE volume 2, HL7
	batteryLow         = term{"MDC_EVT_BATT_LO", 196802}          // IHE volume 3, HL7
	sensorDisconnected = term{"MDC_EVT_SENSOR_DISCONN", 196916}   // HL7
	connected          = term{"MDC_EVT_STAT_CONN", 202860}        // HL7
	disconnected       = term{"MDC_EVT_STAT_DISCONN", 202864}     // HL7
	calibrationNeeded  = term{"MDC_EVT_ADVIS_CALIB_REQD", 203270} // HL7
)

// Values of the attribute MDC_ATTR_VMS_MDS_STAT, the state of a device. IHE volume 3.
const (
	statusOperating    = "operating"
	statusDisconnected = "disconnected"
)

// Values of the attribute MDC_ATTR_POWER_STAT. IHE volume 3.
const (
	powerMains    = "onMains"
	powerBattery  = "onBattery"
	powerCharging = "chargingFull"
)

// Values of the attributes that an alarm has. IHE volume 2, tables B.8.5-1 and B.8.5-3.
const (
	phaseStart     = "start"
	phaseEnd       = "end"
	stateActive    = "active"
	stateInactive  = "inactive"
	priorityMedium = "PM"
	priorityHigh   = "PH"
	alertTechnical = "ST"
)
