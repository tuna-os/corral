# One line from GetCurrentState, as "busctl --json=short" writes it: each
# connector that has a monitor with its current mode (or "off"), then each
# logical monitor with its connectors, scale and position.
.data as [$serial, $monitors, $logical]
| [ $monitors[]
    | .[0][0] + "=" + ([.[1][] | select(.[6]["is-current"].data == true) | "\(.[1])x\(.[2])"] | first // "off") ]
  + [ $logical[]
    | "logical=" + ([.[5][][0]] | join("+")) + "*\(.[2] * 1)@\(.[0]),\(.[1])" ]
| join(" ")
