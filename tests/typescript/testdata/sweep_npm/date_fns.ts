import { runCases, emit, type Case } from "../conformance/sweep/lib";
import { isValid, parseISO, addMonths, differenceInCalendarDays, format, formatISO, parse, startOfWeek, addDays, differenceInMonths, endOfMonth, isLeapYear, getISOWeek } from "date-fns";
const U = (y: number, m: number, d: number) => new Date(Date.UTC(y, m, d));
const cases: Case[] = [
  { name: "isValid(parseISO nope)", run: () => isValid(parseISO("nope")) },
  { name: "parseISO date-time offset", run: () => parseISO("2024-01-02T03:04:05+05:30").getTime() },
  { name: "addMonths over Jan 31", run: () => addMonths(U(2024, 0, 31), 1).toISOString() },
  { name: "addMonths over Jan 31 leap-less", run: () => addMonths(U(2023, 0, 31), 1).toISOString() },
  { name: "differenceInCalendarDays over leap day", run: () => differenceInCalendarDays(U(2024, 2, 1), U(2024, 1, 28)) },
  { name: "format yyyy-MM-dd HH:mm", run: () => format(U(2024, 0, 2), "yyyy-MM-dd HH:mm") },
  { name: "format PPP", run: () => format(U(2024, 0, 2), "PPP") },
  { name: "format EEEE MMMM do", run: () => format(U(2024, 0, 2), "EEEE MMMM do") },
  { name: "formatISO", run: () => formatISO(U(2024, 0, 2)) },
  { name: "parse with format", run: () => parse("02/01/2024", "dd/MM/yyyy", new Date(0)).getTime() },
  { name: "parse invalid", run: () => isValid(parse("99/99/2024", "dd/MM/yyyy", new Date(0))) },
  { name: "startOfWeek weekStartsOn", run: () => [startOfWeek(U(2024, 0, 3), { weekStartsOn: 1 }).toISOString(), startOfWeek(U(2024, 0, 3)).toISOString()] },
  { name: "addDays over DST-free", run: () => addDays(U(2024, 2, 9), 2).toISOString() },
  { name: "differenceInMonths", run: () => differenceInMonths(U(2024, 2, 31), U(2024, 1, 29)) },
  { name: "endOfMonth Feb leap", run: () => endOfMonth(U(2024, 1, 1)).toISOString() },
  { name: "isLeapYear and getISOWeek", run: () => [isLeapYear(U(2100, 0, 1)), getISOWeek(U(2024, 11, 30))] },
];
export function sweepNpm(): void { emit(runCases("date_fns", cases)); }
