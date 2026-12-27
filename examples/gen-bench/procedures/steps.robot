*** Settings ***
Documentation    Steps the signal generator through frequencies, holding each one
...              long enough to be checked on a scope.

*** Variables ***
${GEN}           gen1
@{LEVELS}        1kHz    10kHz    100kHz
${HOLD}          8s

*** Test Cases ***
Steps
    [Documentation]    What was sent to the chip is within its 0.28 Hz step of what was
    ...                asked for. Only an instrument on the output can say what is there.
    [Teardown]    Generator Off    ${GEN}
    FOR    ${level}    IN    @{LEVELS}
        Generator Apply    ${GEN}    ${level}    wave=sine    phase=0    square=on
        Wait Until    gen1.out.on.applied    timeout=2s
        ${sent}=    Read Channel    gen1.out.freq.applied
        Should Be Within    ${sent}    ${level}    0.3Hz
        Settle    ${HOLD}
        Record Step    steps    ${level}    ok
    END

Over The Limit
    [Documentation]    limits.json caps the frequency at 1 MHz. The daemon refuses 2 MHz,
    ...                and the run fails as refused; the teardown still switches the output off.
    [Teardown]    Generator Off    ${GEN}
    Generator Apply    ${GEN}    1kHz
    Generator Apply    ${GEN}    2MHz
    Log    not reached
