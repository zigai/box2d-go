// SPDX-FileCopyrightText: 2026 Erin Catto
// SPDX-License-Identifier: MIT

package box2d_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"github.com/zigai/box2d-go/box2d"
)

// Native Go format validation is supplemental, not interchange with C's native image.
// Only known-good serialized state is truncated; arbitrary ids/physics payloads are
// never dispatched into APIs whose preconditions require valid objects.
func malformedInputSource(tb testing.TB) (*box2d.World, []byte, []byte) {
	tb.Helper()

	def := box2d.DefaultWorldDef()
	def.WorkerCount = 4
	world := box2d.NewWorld(&def)

	tb.Cleanup(func() {
		if world.IsValid() {
			world.Close()
		}
	})

	bodyDef := box2d.DefaultBodyDef()
	bodyDef.Type = box2d.DynamicBody
	bodyDef.Position = box2d.Pos{X: 2, Y: 4}
	body := world.CreateBody(&bodyDef)
	shapeDef := box2d.DefaultShapeDef()
	box := box2d.MakeBox(0.5, 0.5)
	body.CreatePolygonShape(&shapeDef, &box)
	world.Step(1.0/60.0, 4)
	image := box2d.MarshalSnapshot(world)
	recording := box2d.NewRecording(0)
	world.StartRecording(recording)
	world.StopRecording()

	data := bytes.Clone(recording.Data())

	return world, image, data
}

func requireSnapshotCategory(tb testing.TB, err error, category error) {
	tb.Helper()

	var snapshotError *box2d.SnapshotError
	if !errors.As(err, &snapshotError) || snapshotError.Err == nil {
		tb.Fatalf("expected typed snapshot error, got %T: %v", err, err)
	}

	if category != nil && !errors.Is(err, category) {
		tb.Fatalf("snapshot category: got %v, want %v", err, category)
	}
}

func checkMalformedSnapshotHeader(tb testing.TB, selector uint8, delta uint32) {
	tb.Helper()
	world, image, _ := malformedInputSource(tb)
	before := world.StateHash()
	bad := bytes.Clone(image)
	offset := int(selector%3) * 4
	binary.LittleEndian.PutUint32(bad[offset:], binary.LittleEndian.Uint32(bad[offset:])^(delta|1))
	original := bytes.Clone(bad)
	category := []error{box2d.ErrBadMagic, box2d.ErrVersion, box2d.ErrLayout}[selector%3]
	err := world.UnmarshalBinary(bad)
	requireSnapshotCategory(tb, err, category)

	if world.StateHash() != before {
		tb.Fatal("header rejection changed populated world")
	}

	failed, err := box2d.NewWorldFromSnapshot(bad, 4)
	if failed.IsValid() {
		failed.Close()
		tb.Fatal("bad header returned valid world")
	}

	requireSnapshotCategory(tb, err, category)

	if !bytes.Equal(bad, original) {
		tb.Fatal("snapshot rejection mutated input bytes")
	}

	clone, err := box2d.NewWorldFromSnapshot(image, 4)
	if err != nil {
		tb.Fatalf("independent valid construction after rejection: %v", err)
	}
	defer clone.Close()

	world.Step(1.0/60.0, 4)
	clone.Step(1.0/60.0, 4)

	if clone.StateHash() != world.StateHash() {
		tb.Fatal("rejection poisoned subsequent native simulation")
	}
}

func checkMalformedSavedPayload(tb testing.TB, cut uint32) {
	tb.Helper()
	world, image, recording := malformedInputSource(tb)
	before := world.StateHash()
	// Every generated input retains its native header but ends before the complete
	// payload. This bounds allocations by the one-body image and exercises all
	// count/element length boundaries without inventing arbitrary native objects.
	end := 16 + int(cut%uint32(len(image)-16))
	bad := bytes.Clone(image[:end])
	original := bytes.Clone(bad)

	failed, err := box2d.NewWorldFromSnapshot(bad, 4)
	if failed.IsValid() {
		failed.Close()
		tb.Fatalf("truncated payload accepted at byte %d/%d", end, len(image))
	}

	requireSnapshotCategory(tb, err, nil)

	if !bytes.Equal(bad, original) {
		tb.Fatal("constructor changed malformed input bytes")
	}

	// In-place rebuilds retain their original world until the caller destroys it.
	// Teardown must also tolerate a partially replaced id pool or solver-set array.
	restored, err := box2d.NewWorldFromSnapshot(image, 4)
	if err != nil {
		tb.Fatalf("valid restore target construction: %v", err)
	}

	tb.Cleanup(func() {
		if restored.IsValid() {
			restored.Close()
		}
	})
	requireSnapshotCategory(tb, restored.UnmarshalBinary(bad), nil)
	restored.Close()

	if restored.IsValid() {
		tb.Fatal("failed restore cleanup left world valid")
	}

	if !bytes.Equal(bad, original) {
		tb.Fatal("restore changed malformed input bytes")
	}

	checkMalformedReplayPayload(tb, world, before, recording, bad)
}

func TestMalformedSavedInputCorpus(t *testing.T) {
	for _, seed := range []struct {
		selector uint8
		delta    uint32
	}{{0, 1}, {1, 0xffffffff}, {2, 0x80000000}} {
		t.Run([]string{"magic", "version", "layout"}[seed.selector], func(t *testing.T) {
			checkMalformedSnapshotHeader(t, seed.selector, seed.delta)
		})
	}

	for _, cut := range []uint32{0, 1, 15, 31, 63, 127, 255, 511, 1023, 0xffffffff} {
		t.Run("truncated-payload", func(t *testing.T) { checkMalformedSavedPayload(t, cut) })
	}
}

func TestMalformedSavedPayloadLeavesWorldsIntact(t *testing.T) {
	world, image, _ := malformedInputSource(t)
	bad := bytes.Clone(image[:16])
	original := bytes.Clone(bad)
	before := world.StateHash()
	scale := box2d.LengthUnitsPerMeter()

	failed, err := box2d.NewWorldFromSnapshot(bad, 4)
	if failed.IsValid() {
		failed.Close()
		t.Fatal("failed constructor returned usable world")
	}

	requireSnapshotCategory(t, err, nil)

	if !bytes.Equal(bad, original) || world.StateHash() != before ||
		box2d.LengthUnitsPerMeter() != scale {
		t.Fatal("failed constructor changed input, independent world, or length scale")
	}

	valid, err := box2d.NewWorldFromSnapshot(image, 4)
	if err != nil {
		t.Fatalf("valid constructor after failure: %v", err)
	}
	defer valid.Close()

	valid.Step(1.0/60.0, 4)
	world.Step(1.0/60.0, 4)

	if valid.StateHash() != world.StateHash() {
		t.Fatal("failed constructor poisoned subsequent simulation")
	}
}

func FuzzMalformedSnapshotHeader(f *testing.F) {
	f.Add(uint8(0), uint32(1))
	f.Add(uint8(1), uint32(0xffffffff))
	f.Add(uint8(2), uint32(0x80000000))
	f.Fuzz(func(t *testing.T, selector uint8, delta uint32) {
		checkMalformedSnapshotHeader(t, selector, delta)
	})
}

func FuzzMalformedSavedPayload(f *testing.F) {
	for _, cut := range []uint32{0, 1, 15, 31, 63, 127, 255, 511, 1023, 0xffffffff} {
		f.Add(cut)
	}

	f.Fuzz(func(t *testing.T, cut uint32) { checkMalformedSavedPayload(t, cut) })
}

// Panic metadata is Go-defined evidence. The paired TestInvalidInput retains the C
// guard rejection and state contract.
func TestInputGuardAssertionErrorNative(t *testing.T) {
	world, _, _ := malformedInputSource(t)
	before, gravity := world.StateHash(), world.Gravity()

	for _, bad := range badInputValues {
		var caught any

		func() {
			defer func() { caught = recover() }()

			world.SetGravity(box2d.Vec2{X: bad})
		}()

		assertion, ok := caught.(*box2d.AssertError)
		if !ok {
			t.Fatalf("guard panic: got %T, want *AssertError", caught)
		}

		if assertion.Condition == "" || assertion.File == "" || assertion.Line <= 0 {
			t.Fatalf("assertion metadata: %#v", assertion)
		}

		if world.StateHash() != before || world.Gravity() != gravity {
			t.Fatal("rejected guarded setter changed world")
		}
	}

	world.Step(1.0/60.0, 4)

	if world.StateHash() == before {
		t.Fatal("valid step did not advance populated world after guard failures")
	}
}

func checkMalformedReplayPayload(
	tb testing.TB,
	world *box2d.World,
	before uint64,
	recording []byte, bad []byte,
) {
	tb.Helper()
	// Replay has no dedicated typed header error, but embedded snapshot failure
	// must preserve the SnapshotError cause and restore its global length scale.
	data := append(bytes.Clone(recording[:32]), bad...)
	binary.LittleEndian.PutUint64(data[24:], uint64(len(bad)))

	scale := box2d.LengthUnitsPerMeter()
	binary.LittleEndian.PutUint32(data[12:], math.Float32bits(scale*2))
	originalReplay := bytes.Clone(data)

	player, err := box2d.NewReplay(data, 4)
	if player != nil {
		player.Close()
		tb.Fatal("truncated embedded snapshot returned usable player")
	}

	requireSnapshotCategory(tb, err, nil)

	if box2d.LengthUnitsPerMeter() != scale {
		tb.Fatal("failed replay leaked recording length scale")
	}

	if !bytes.Equal(data, originalReplay) {
		tb.Fatal("failed replay changed input bytes")
	}

	if world.StateHash() != before {
		tb.Fatal("failed constructors changed independent live world")
	}

	valid, err := box2d.NewReplay(recording, 4)
	if err != nil {
		tb.Fatalf("valid replay after failure: %v", err)
	}

	valid.World().Step(1.0/60.0, 4)
	world.Step(1.0/60.0, 4)

	if valid.World().StateHash() != world.StateHash() {
		valid.Close()
		tb.Fatal("failed replay poisoned independent simulation")
	}

	valid.Close()

	if box2d.LengthUnitsPerMeter() != scale {
		tb.Fatal("valid replay cleanup changed length scale")
	}
}

func requireAssertPanic(t *testing.T, label string, call func()) {
	t.Helper()

	var caught any

	func() {
		defer func() { caught = recover() }()

		call()
	}()

	if _, ok := caught.(*box2d.AssertError); !ok {
		t.Fatalf("%s: got panic %T (%v), want *box2d.AssertError", label, caught, caught)
	}
}

func TestJointNegativeMotorLimitsRejected(t *testing.T) {
	wdef := box2d.DefaultWorldDef()
	wdef.WorkerCount = 1
	wdef.Gravity = box2d.Vec2{}

	w := box2d.NewWorld(&wdef)
	defer w.Close()

	anchorDef := box2d.DefaultBodyDef()
	anchor := w.CreateBody(&anchorDef)
	bdef := box2d.DefaultBodyDef()
	bdef.Type = box2d.DynamicBody
	body := w.CreateBody(&bdef)
	sd := box2d.DefaultShapeDef()
	body.CreateCircleShape(&sd, &box2d.Circle{Radius: 0.5})

	pdef := box2d.DefaultPrismaticJointDef()
	pdef.Base.BodyA, pdef.Base.BodyB = anchor, body
	pdef.MaxMotorForce = -1

	requireAssertPanic(
		t,
		"CreatePrismaticJoint(-MaxMotorForce)",
		func() { w.CreatePrismaticJoint(&pdef) },
	)

	pdef.MaxMotorForce = 10
	pj := w.CreatePrismaticJoint(&pdef)

	requireAssertPanic(t, "PrismaticJoint.SetMaxMotorForce(-1)", func() { pj.SetMaxMotorForce(-1) })

	rdef := box2d.DefaultRevoluteJointDef()
	rdef.Base.BodyA, rdef.Base.BodyB = anchor, body
	rdef.MaxMotorTorque = -1

	requireAssertPanic(
		t,
		"CreateRevoluteJoint(-MaxMotorTorque)",
		func() { w.CreateRevoluteJoint(&rdef) },
	)

	rdef.MaxMotorTorque = 10
	rj := w.CreateRevoluteJoint(&rdef)

	requireAssertPanic(
		t,
		"RevoluteJoint.SetMaxMotorTorque(-1)",
		func() { rj.SetMaxMotorTorque(-1) },
	)

	wjdef := box2d.DefaultWheelJointDef()
	wjdef.Base.BodyA, wjdef.Base.BodyB = anchor, body
	wjdef.MaxMotorTorque = -1

	requireAssertPanic(
		t,
		"CreateWheelJoint(-MaxMotorTorque)",
		func() { w.CreateWheelJoint(&wjdef) },
	)

	wjdef.MaxMotorTorque = 10
	wj := w.CreateWheelJoint(&wjdef)

	requireAssertPanic(t, "WheelJoint.SetMaxMotorTorque(-1)", func() { wj.SetMaxMotorTorque(-1) })

	ddef := box2d.DefaultDistanceJointDef()
	ddef.Base.BodyA, ddef.Base.BodyB = anchor, body
	ddef.MaxMotorForce = -1

	requireAssertPanic(
		t,
		"CreateDistanceJoint(-MaxMotorForce)",
		func() { w.CreateDistanceJoint(&ddef) },
	)

	ddef.MaxMotorForce = 10
	dj := w.CreateDistanceJoint(&ddef)

	requireAssertPanic(t, "DistanceJoint.SetMaxMotorForce(-1)", func() { dj.SetMaxMotorForce(-1) })

	mdef := box2d.DefaultMotorJointDef()
	mdef.Base.BodyA, mdef.Base.BodyB = anchor, body
	mdef.MaxVelocityForce = -1

	requireAssertPanic(
		t,
		"CreateMotorJoint(-MaxVelocityForce)",
		func() { w.CreateMotorJoint(&mdef) },
	)

	mdef.MaxVelocityForce = 10
	mdef.MaxVelocityTorque = -1

	requireAssertPanic(
		t,
		"CreateMotorJoint(-MaxVelocityTorque)",
		func() { w.CreateMotorJoint(&mdef) },
	)

	mdef.MaxVelocityTorque = 10
	mdef.MaxSpringForce = -1

	requireAssertPanic(t, "CreateMotorJoint(-MaxSpringForce)", func() { w.CreateMotorJoint(&mdef) })

	mdef.MaxSpringForce = 10
	mdef.MaxSpringTorque = -1

	requireAssertPanic(
		t,
		"CreateMotorJoint(-MaxSpringTorque)",
		func() { w.CreateMotorJoint(&mdef) },
	)

	mdef.MaxSpringTorque = 10
	mj := w.CreateMotorJoint(&mdef)

	requireAssertPanic(
		t,
		"MotorJoint.SetMaxVelocityForce(-1)",
		func() { mj.SetMaxVelocityForce(-1) },
	)
	requireAssertPanic(
		t,
		"MotorJoint.SetMaxVelocityTorque(-1)",
		func() { mj.SetMaxVelocityTorque(-1) },
	)

	mvdef := box2d.DefaultMoverJointDef()
	mvdef.Base.BodyA, mvdef.Base.BodyB = anchor, body
	mvdef.MaxVelocityForce = box2d.Vec2{X: -1, Y: 10}

	requireAssertPanic(
		t,
		"CreateMoverJoint(-MaxVelocityForce.X)",
		func() { w.CreateMoverJoint(&mvdef) },
	)

	mvdef.MaxVelocityForce = box2d.Vec2{X: 10, Y: -1}

	requireAssertPanic(
		t,
		"CreateMoverJoint(-MaxVelocityForce.Y)",
		func() { w.CreateMoverJoint(&mvdef) },
	)

	mvdef.MaxVelocityForce = box2d.Vec2{X: 10, Y: 10}
	mvj := w.CreateMoverJoint(&mvdef)

	requireAssertPanic(t, "MoverJoint.SetMaxVelocityForce(-X)", func() {
		mvj.SetMaxVelocityForce(box2d.Vec2{X: -1, Y: 10})
	})
	requireAssertPanic(t, "MoverJoint.SetMaxVelocityForce(-Y)", func() {
		mvj.SetMaxVelocityForce(box2d.Vec2{X: 10, Y: -1})
	})
}

func TestJointNegativeSpringParametersRejected(t *testing.T) {
	wdef := box2d.DefaultWorldDef()
	wdef.WorkerCount = 1
	wdef.Gravity = box2d.Vec2{}

	w := box2d.NewWorld(&wdef)
	defer w.Close()

	anchorDef := box2d.DefaultBodyDef()
	anchor := w.CreateBody(&anchorDef)
	bdef := box2d.DefaultBodyDef()
	bdef.Type = box2d.DynamicBody
	bdef.Position = box2d.Pos{X: 1}
	body := w.CreateBody(&bdef)
	sd := box2d.DefaultShapeDef()
	body.CreateCircleShape(&sd, &box2d.Circle{Radius: 0.5})

	ddef := box2d.DefaultDistanceJointDef()
	ddef.Base.BodyA, ddef.Base.BodyB = anchor, body
	ddef.Hertz = -1

	requireAssertPanic(t, "CreateDistanceJoint(-Hertz)", func() { w.CreateDistanceJoint(&ddef) })

	ddef.Hertz = 2
	ddef.DampingRatio = -1

	requireAssertPanic(
		t,
		"CreateDistanceJoint(-DampingRatio)",
		func() { w.CreateDistanceJoint(&ddef) },
	)

	ddef.DampingRatio = 0.5
	dj := w.CreateDistanceJoint(&ddef)

	requireAssertPanic(t, "DistanceJoint.SetSpringHertz(-1)", func() { dj.SetSpringHertz(-1) })
	requireAssertPanic(
		t,
		"DistanceJoint.SetSpringDampingRatio(-1)",
		func() { dj.SetSpringDampingRatio(-1) },
	)

	pdef := box2d.DefaultPrismaticJointDef()
	pdef.Base.BodyA, pdef.Base.BodyB = anchor, body
	pdef.Hertz = -1

	requireAssertPanic(t, "CreatePrismaticJoint(-Hertz)", func() { w.CreatePrismaticJoint(&pdef) })

	pdef.Hertz = 2
	pdef.DampingRatio = -1

	requireAssertPanic(
		t,
		"CreatePrismaticJoint(-DampingRatio)",
		func() { w.CreatePrismaticJoint(&pdef) },
	)

	pdef.DampingRatio = 0.5
	pj := w.CreatePrismaticJoint(&pdef)

	requireAssertPanic(t, "PrismaticJoint.SetSpringHertz(-1)", func() { pj.SetSpringHertz(-1) })
	requireAssertPanic(
		t,
		"PrismaticJoint.SetSpringDampingRatio(-1)",
		func() { pj.SetSpringDampingRatio(-1) },
	)

	rdef := box2d.DefaultRevoluteJointDef()
	rdef.Base.BodyA, rdef.Base.BodyB = anchor, body
	rdef.Hertz = -1

	requireAssertPanic(t, "CreateRevoluteJoint(-Hertz)", func() { w.CreateRevoluteJoint(&rdef) })

	rdef.Hertz = 2
	rdef.DampingRatio = -1

	requireAssertPanic(
		t,
		"CreateRevoluteJoint(-DampingRatio)",
		func() { w.CreateRevoluteJoint(&rdef) },
	)

	rdef.DampingRatio = 0.5
	rj := w.CreateRevoluteJoint(&rdef)

	requireAssertPanic(t, "RevoluteJoint.SetSpringHertz(-1)", func() { rj.SetSpringHertz(-1) })
	requireAssertPanic(
		t,
		"RevoluteJoint.SetSpringDampingRatio(-1)",
		func() { rj.SetSpringDampingRatio(-1) },
	)

	wjdef := box2d.DefaultWheelJointDef()
	wjdef.Base.BodyA, wjdef.Base.BodyB = anchor, body
	wjdef.Hertz = -1

	requireAssertPanic(t, "CreateWheelJoint(-Hertz)", func() { w.CreateWheelJoint(&wjdef) })

	wjdef.Hertz = 2
	wjdef.DampingRatio = -1

	requireAssertPanic(t, "CreateWheelJoint(-DampingRatio)", func() { w.CreateWheelJoint(&wjdef) })

	wjdef.DampingRatio = 0.5
	wj := w.CreateWheelJoint(&wjdef)

	requireAssertPanic(t, "WheelJoint.SetSpringHertz(-1)", func() { wj.SetSpringHertz(-1) })
	requireAssertPanic(
		t,
		"WheelJoint.SetSpringDampingRatio(-1)",
		func() { wj.SetSpringDampingRatio(-1) },
	)

	wldef := box2d.DefaultWeldJointDef()
	wldef.Base.BodyA, wldef.Base.BodyB = anchor, body
	wldef.LinearHertz = -1

	requireAssertPanic(t, "CreateWeldJoint(-LinearHertz)", func() { w.CreateWeldJoint(&wldef) })

	wldef.LinearHertz = 2
	wldef.AngularHertz = -1

	requireAssertPanic(t, "CreateWeldJoint(-AngularHertz)", func() { w.CreateWeldJoint(&wldef) })

	wldef.AngularHertz = 2
	wldef.LinearDampingRatio = -1

	requireAssertPanic(
		t,
		"CreateWeldJoint(-LinearDampingRatio)",
		func() { w.CreateWeldJoint(&wldef) },
	)

	wldef.LinearDampingRatio = 0.5
	wldef.AngularDampingRatio = -1

	requireAssertPanic(
		t,
		"CreateWeldJoint(-AngularDampingRatio)",
		func() { w.CreateWeldJoint(&wldef) },
	)

	wldef.AngularDampingRatio = 0.5
	wlj := w.CreateWeldJoint(&wldef)

	requireAssertPanic(t, "WeldJoint.SetLinearHertz(-1)", func() { wlj.SetLinearHertz(-1) })
	requireAssertPanic(
		t,
		"WeldJoint.SetLinearDampingRatio(-1)",
		func() { wlj.SetLinearDampingRatio(-1) },
	)
	requireAssertPanic(t, "WeldJoint.SetAngularHertz(-1)", func() { wlj.SetAngularHertz(-1) })
	requireAssertPanic(
		t,
		"WeldJoint.SetAngularDampingRatio(-1)",
		func() { wlj.SetAngularDampingRatio(-1) },
	)

	mdef := box2d.DefaultMotorJointDef()
	mdef.Base.BodyA, mdef.Base.BodyB = anchor, body
	mdef.LinearHertz = -1

	requireAssertPanic(t, "CreateMotorJoint(-LinearHertz)", func() { w.CreateMotorJoint(&mdef) })

	mdef.LinearHertz = 2
	mdef.LinearDampingRatio = -1

	requireAssertPanic(
		t,
		"CreateMotorJoint(-LinearDampingRatio)",
		func() { w.CreateMotorJoint(&mdef) },
	)

	mdef.LinearDampingRatio = 0.5
	mdef.AngularHertz = -1

	requireAssertPanic(t, "CreateMotorJoint(-AngularHertz)", func() { w.CreateMotorJoint(&mdef) })

	mdef.AngularHertz = 2
	mdef.AngularDampingRatio = -1

	requireAssertPanic(
		t,
		"CreateMotorJoint(-AngularDampingRatio)",
		func() { w.CreateMotorJoint(&mdef) },
	)

	mdef.AngularDampingRatio = 0.5
	mj := w.CreateMotorJoint(&mdef)

	requireAssertPanic(t, "MotorJoint.SetLinearHertz(-1)", func() { mj.SetLinearHertz(-1) })
	requireAssertPanic(
		t,
		"MotorJoint.SetLinearDampingRatio(-1)",
		func() { mj.SetLinearDampingRatio(-1) },
	)
	requireAssertPanic(t, "MotorJoint.SetAngularHertz(-1)", func() { mj.SetAngularHertz(-1) })
	requireAssertPanic(
		t,
		"MotorJoint.SetAngularDampingRatio(-1)",
		func() { mj.SetAngularDampingRatio(-1) },
	)

	pgdef := box2d.DefaultPogoJointDef()
	pgdef.Base.BodyA, pgdef.Base.BodyB = anchor, body
	pgdef.Normal = box2d.Vec2{Y: 1}
	pgj := w.CreatePogoJoint(&pgdef)

	requireAssertPanic(t, "PogoJoint.SetSpringHertz(-1)", func() { pgj.SetSpringHertz(-1) })
	requireAssertPanic(
		t,
		"PogoJoint.SetSpringDampingRatio(-1)",
		func() { pgj.SetSpringDampingRatio(-1) },
	)
}

func TestReplayInvalidLengthScaleRejected(t *testing.T) {
	def := box2d.DefaultWorldDef()
	def.WorkerCount = 1

	world := box2d.NewWorld(&def)
	defer world.Close()

	rec := box2d.NewRecording(0)
	world.StartRecording(rec)
	world.StopRecording()

	before := box2d.LengthUnitsPerMeter()

	for _, badScale := range []float32{
		1e37,
		float32(math.Inf(1)),
		float32(math.Inf(-1)),
		float32(math.NaN()),
		0,
		-1,
	} {
		data := bytes.Clone(rec.Data())
		binary.LittleEndian.PutUint32(data[12:], math.Float32bits(badScale))

		player, err := box2d.NewReplay(data, 1)
		if player != nil {
			player.Close()
			t.Fatalf("scale %v returned non-nil player", badScale)
		}

		if !errors.Is(err, box2d.ErrCorrupt) {
			t.Fatalf("scale %v err = %v, want ErrCorrupt", badScale, err)
		}

		if err := box2d.ValidateReplay(data, 1); !errors.Is(err, box2d.ErrCorrupt) {
			t.Fatalf("ValidateReplay scale %v err = %v, want ErrCorrupt", badScale, err)
		}

		if box2d.LengthUnitsPerMeter() != before {
			t.Fatalf(
				"scale %v leaked length scale %v (want %v)",
				badScale,
				box2d.LengthUnitsPerMeter(),
				before,
			)
		}
	}
}

func TestBodySetTargetTransformDenormalDt(t *testing.T) {
	def := box2d.DefaultWorldDef()
	def.WorkerCount = 1

	w := box2d.NewWorld(&def)
	defer w.Close()

	bd := box2d.DefaultBodyDef()
	bd.Type = box2d.KinematicBody
	bd.Position = box2d.Pos{Y: 3}
	k := w.CreateBody(&bd)
	sd := box2d.DefaultShapeDef()
	box := box2d.MakeBox(0.5, 0.5)
	k.CreatePolygonShape(&sd, &box)

	target := box2d.WorldTransform{P: k.Position(), Q: k.Rotation()}
	k.SetTargetTransform(target, 1e-45, true)

	if v := k.LinearVelocity(); !v.IsValid() || !box2d.IsValidFloat(k.AngularVelocity()) {
		t.Fatalf("stored nonfinite velocity v=%v w=%v", v, k.AngularVelocity())
	}

	moved := box2d.WorldTransform{P: box2d.Pos{X: 1e10, Y: 3}, Q: k.Rotation()}
	k.SetTargetTransform(moved, 1e-30, true)

	if v := k.LinearVelocity(); !v.IsValid() || !box2d.IsValidFloat(k.AngularVelocity()) {
		t.Fatalf("overflowing delta stored nonfinite velocity v=%v w=%v", v, k.AngularVelocity())
	}

	w.Step(1.0/60.0, 4)
}

func TestWorldSetGravityLockedRejected(t *testing.T) {
	def := box2d.DefaultWorldDef()
	def.WorkerCount = 1

	w := box2d.NewWorld(&def)
	defer w.Close()

	gbd := box2d.DefaultBodyDef()
	gbd.Position = box2d.Pos{Y: -1}
	g := w.CreateBody(&gbd)
	gsd := box2d.DefaultShapeDef()
	gsd.EnablePreSolveEvents = true
	gbox := box2d.MakeBox(40, 1)
	g.CreatePolygonShape(&gsd, &gbox)

	bd := box2d.DefaultBodyDef()
	bd.Type = box2d.DynamicBody
	bd.Position = box2d.Pos{X: 0, Y: 0.5}
	b := w.CreateBody(&bd)
	sd := box2d.DefaultShapeDef()
	sd.EnablePreSolveEvents = true
	box := box2d.MakeBox(0.5, 0.5)
	b.CreatePolygonShape(&sd, &box)

	wantGravity := w.Gravity()

	var caught any

	done := false

	w.SetPreSolveCallback(func(a, b box2d.Shape, m *box2d.Manifold) {
		if done {
			return
		}

		done = true

		defer func() { caught = recover() }()

		w.SetGravity(box2d.Vec2{Y: 99})
	}, nil)

	for range 10 {
		w.Step(1.0/60.0, 4)
	}

	if !done {
		t.Fatal("pre-solve callback did not run")
	}

	if _, ok := caught.(*box2d.AssertError); !ok {
		t.Fatalf("SetGravity while locked panic = %T (%v), want *box2d.AssertError", caught, caught)
	}

	if w.Gravity() != wantGravity {
		t.Fatalf("gravity = %v, want %v", w.Gravity(), wantGravity)
	}
}
