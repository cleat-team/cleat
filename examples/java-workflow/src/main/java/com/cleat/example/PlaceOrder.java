package com.cleat.example;

import cleat.HostCalls;
import cleat.CleatEntry;
import cleat.CleatResult;

import java.util.HashMap;
import java.util.Map;

/**
 * Example order processing workflow using the cleat Java SDK.
 *
 * This workflow implements a Saga-like compensation pattern:
 * <ol>
 *   <li>Reserves inventory</li>
 *   <li>Charges payment (with compensation on failure)</li>
 *   <li>Creates shipment (with compensation on failure)</li>
 *   <li>Sends notification (best-effort, no compensation needed)</li>
 * </ol>
 *
 * Each step that modifies state has a compensating action that is invoked
 * if a subsequent step fails, ensuring eventual consistency.
 */
public class PlaceOrder {

    /**
     * Main order placement workflow entry point.
     * <p>
     * Accepts a JSON order input and orchestrates inventory reservation,
     * payment processing, shipment creation, and notification.
     *
     * @param h     the {@link HostCalls} instance for durable orchestration
     * @param input the JSON-encoded order input string
     * @return a map that is serialised to a JSON object: {@code status} on success,
     *         {@code error} on failure (return a {@code Map}, not a JSON {@code String},
     *         which the generated wrapper would encode a second time)
     */
    @CleatEntry(name = "place_order")
    public static Map<String, Object> placeOrder(HostCalls h, String input) {
        // Validate input
        if (input == null || input.isEmpty() || input.equals("{}")) {
            return outcome("error", "empty order input");
        }

        // Step 1: Reserve inventory
        String reserveReq = "{\"reservation\":" + input + "}";
        CleatResult<String> reserveResult = h.cleatCall("inventory", "Reserve", reserveReq);
        if (reserveResult.isErr()) {
            return outcome("error", "inventory reserve failed: " + reserveResult.getError());
        }
        String reservationJSON = reserveResult.getValue();

        // Step 2: Charge payment
        String chargeReq = "{\"charge\":" + input + "}";
        CleatResult<String> chargeResult = h.cleatCall("payments", "Charge", chargeReq);
        if (chargeResult.isErr()) {
            // Compensate: release inventory
            String releaseReq = "{\"release\":" + reservationJSON + "}";
            h.cleatCall("inventory", "Release", releaseReq);
            return outcome("error", "payment failed: " + chargeResult.getError());
        }

        // Step 3: Create shipment
        String shipReq = "{\"shipment\":" + input + ",\"reservation\":" + reservationJSON + "}";
        CleatResult<String> shipResult = h.cleatCall("shipping", "CreateShipment", shipReq);
        if (shipResult.isErr()) {
            // Compensate: refund payment + release inventory
            String refundReq = "{\"refund\":" + chargeResult.getValue() + "}";
            h.cleatCall("payments", "Refund", refundReq);
            String releaseReq = "{\"release\":" + reservationJSON + "}";
            h.cleatCall("inventory", "Release", releaseReq);
            return outcome("error", "shipping failed: " + shipResult.getError());
        }

        // Step 4: Best-effort notification
        String notifyReq = "{\"notification\":" + input + "}";
        h.cleatCall("notifications", "SendEmail", notifyReq);

        return outcome("status", "shipped");
    }

    /**
     * Cancel order workflow entry point.
     * <p>
     * Checks for a cancellation signal before proceeding with
     * cancellation logic.
     *
     * @param h     the {@link HostCalls} instance for durable orchestration
     * @param input the JSON-encoded order identifier
     * @return a map that is serialised to a JSON object, as for {@link #placeOrder}
     */
    @CleatEntry(name = "cancel_order")
    public static Map<String, Object> cancelOrder(HostCalls h, String input) {
        // Check for cancellation signal
        CleatResult<Boolean> cancelCheck = h.pollCancellation();
        if (cancelCheck.isOk() && cancelCheck.getValue()) {
            return outcome("status", "cancelled");
        }

        // Proceed with cancellation
        String cancelReq = "{\"cancel\":" + input + "}";
        CleatResult<String> result = h.cleatCall("orders", "Cancel", cancelReq);
        if (result.isErr()) {
            return outcome("error", "cancellation failed: " + result.getError());
        }

        return outcome("status", "cancelled");
    }

    /**
     * Build a one-entry result. The generated wrapper serialises the returned
     * map with {@code JsonHelper.stringify}, which escapes the values itself.
     */
    private static Map<String, Object> outcome(String key, String value) {
        Map<String, Object> m = new HashMap<>();
        m.put(key, value);
        return m;
    }
}
