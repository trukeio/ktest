*** Settings ***
Documentation    Steps the signal generator through frequencies that all show on a scope at
...              200 us/div, and has the scope take acquisitions at each of them.

*** Variables ***
${GEN}           gen1
@{LEVELS}        500Hz    1kHz    2kHz    5kHz
${HOLD}          3s

*** Test Cases ***
Sweep
    [Documentation]    A step passes when the scope has triggered at that frequency: the
    ...                second acquisition after the change was armed after it. What the
    ...                waveforms look like is in the recording, not judged here.
    [Teardown]    Generator Off    ${GEN}
    FOR    ${level}    IN    @{LEVELS}
        Generator Apply    ${GEN}    ${level}    wave=sine    phase=0    square=on
        Wait Until    gen1.out.on.applied    timeout=2s
        ${sent}=    Read Channel    gen1.out.freq.applied
        Should Be Within    ${sent}    ${level}    0.3Hz
        ${run}=    Read Channel    scope1.acq.run
        Wait Until    scope1.acq.run > ${run}    timeout=5s
        ${run}=    Read Channel    scope1.acq.run
        Wait Until    scope1.acq.run > ${run}    timeout=5s
        Settle    ${HOLD}
        Record Step    sweep    ${level}    ok
    END
